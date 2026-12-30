import AppKit
import Dispatch
import FairyCore

/// Bounded 256-entry LRU offscreen static `NSImage` cache for 3D bot avatars.
/// Automatically clears on macOS memory pressure (`warning` / `critical`) via `DispatchSourceMemoryPressure`.
@MainActor
public final class BotAvatarMacStaticCache {
    public static let shared = BotAvatarMacStaticCache()
    public static let maxEntries = 256

    public struct CacheKey: Hashable, Sendable {
        public let shape: BotAvatarShape
        public let color: BotAvatarColorID
        public let restPose: BotAvatarRestPose
        public let dipSizeX10: Int
        public let canvasDipX10: Int
        public let scaleX10: Int
        public let mood: BotAvatarMood
        public let ringState: BotAvatarRingState
        public let appearance: BotAvatarColorMode

        public init(
            shape: BotAvatarShape,
            color: BotAvatarColorID,
            restPose: BotAvatarRestPose = .center,
            dipSize: CGFloat,
            canvasDip: CGFloat,
            displayScale: CGFloat,
            mood: BotAvatarMood = .idle,
            ringState: BotAvatarRingState = .none,
            appearance: BotAvatarColorMode
        ) {
            self.shape = shape
            self.color = color
            self.restPose = restPose
            self.dipSizeX10 = Int((max(1.0, dipSize) * 10.0).rounded())
            self.canvasDipX10 = Int((max(dipSize, canvasDip) * 10.0).rounded())
            self.scaleX10 = Int((max(1.0, displayScale) * 10.0).rounded())
            self.mood = mood
            self.ringState = ringState
            self.appearance = appearance
        }
    }

    private let capacity: Int
    private var entries: [CacheKey: NSImage] = [:]
    private var lruOrder: [CacheKey] = []
    public private(set) var hitCount: Int = 0
    public private(set) var missCount: Int = 0
    nonisolated(unsafe) private var memoryPressureSource: (any DispatchSourceMemoryPressure)?

    public init(capacity: Int = BotAvatarMacStaticCache.maxEntries, observeMemoryPressure: Bool = true) {
        self.capacity = max(1, capacity)
        if observeMemoryPressure {
            let source = DispatchSource.makeMemoryPressureSource(
                eventMask: [.warning, .critical],
                queue: .main
            )
            source.setEventHandler { [weak self] in
                MainActor.assumeIsolated {
                    self?.clearAll()
                }
            }
            source.resume()
            self.memoryPressureSource = source
        }
    }

    deinit {
        memoryPressureSource?.cancel()
        memoryPressureSource = nil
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
    ) -> NSImage {
        let resolvedCanvas = max(dipSize, canvasDip ?? dipSize)
        let key = CacheKey(
            shape: shape,
            color: color,
            restPose: restPose,
            dipSize: dipSize,
            canvasDip: resolvedCanvas,
            displayScale: displayScale,
            mood: mood,
            ringState: ringState,
            appearance: mode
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
        let rendered = BotAvatarMacMetalRenderer.shared.renderOffscreenNSImage(
            params: params,
            displayScale: displayScale
        )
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

    private func insert(_ image: NSImage, for key: CacheKey) {
        entries[key] = image
        touch(key)
        while lruOrder.count > capacity {
            let oldest = lruOrder.removeFirst()
            entries.removeValue(forKey: oldest)
        }
    }
}
