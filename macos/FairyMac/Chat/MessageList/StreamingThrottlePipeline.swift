import AppKit
import FairyCore
import Foundation
import MarkdownParser
import MarkdownView

/// Pure deterministic throttle engine for high-frequency SSE streaming:
/// - Text delta batching at `16ms` (60Hz)
/// - `<fairy_status>` shimmer banner throttling at `150ms`
public struct StreamingThrottleState: Sendable, Equatable {
    public let deltaInterval: TimeInterval
    public let statusInterval: TimeInterval

    public private(set) var bufferedDelta: String = ""
    public private(set) var lastDeltaEmitTime: TimeInterval?

    public private(set) var pendingStatus: String?
    public private(set) var lastStatusEmitTime: TimeInterval?

    public init(
        deltaInterval: TimeInterval = 0.016,
        statusInterval: TimeInterval = 0.150
    ) {
        self.deltaInterval = max(0.001, deltaInterval)
        self.statusInterval = max(0.010, statusInterval)
    }

    public mutating func receiveDelta(_ text: String, at timestamp: TimeInterval) -> String? {
        guard !text.isEmpty else { return nil }
        bufferedDelta += text
        if let last = lastDeltaEmitTime, (timestamp - last) < deltaInterval {
            return nil
        }
        return flushDelta(at: timestamp)
    }

    public mutating func flushDelta(at timestamp: TimeInterval) -> String? {
        guard !bufferedDelta.isEmpty else { return nil }
        let out = bufferedDelta
        bufferedDelta.removeAll(keepingCapacity: true)
        lastDeltaEmitTime = timestamp
        return out
    }

    public mutating func receiveStatus(_ text: String, at timestamp: TimeInterval) -> String? {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        pendingStatus = trimmed
        if let last = lastStatusEmitTime, (timestamp - last) < statusInterval {
            return nil
        }
        return flushStatus(at: timestamp)
    }

    public mutating func flushStatus(at timestamp: TimeInterval) -> String? {
        guard let status = pendingStatus else { return nil }
        pendingStatus = nil
        lastStatusEmitTime = timestamp
        return status
    }
}

/// Cache key for precomputed `MarkdownParser.ParseResult` snapshots keyed by settled Markdown text.
public struct MarkdownParseCacheKey: Hashable, Sendable {
    public let markdown: String
    public let isStreaming: Bool

    public init(markdown: String, isStreaming: Bool) {
        self.markdown = markdown
        self.isStreaming = isStreaming
    }
}

/// Background actor parsing Markdown off the main thread via `FairyMacMarkdownParser`
/// (`cmark-gfm` + LaTeX) with bounded LRU caching for settled messages.
/// Streaming parses (`isStreaming == true`) intentionally bypass the historical LRU cache
/// so active token streams never evict settled conversation history.
public actor MarkdownPrecomputeActor {
    public static let shared = MarkdownPrecomputeActor()

    private var parseCache: [MarkdownParseCacheKey: MarkdownParser.ParseResult] = [:]
    private var lruOrder: [MarkdownParseCacheKey] = []
    private let maxCacheEntries: Int

    public private(set) var cacheHits: Int = 0
    public private(set) var cacheMisses: Int = 0

    public init(maxCacheEntries: Int = 256) {
        self.maxCacheEntries = max(16, maxCacheEntries)
    }

    /// Parses Markdown into a `Sendable` `MarkdownParser.ParseResult`.
    /// Settled messages (`isStreaming == false`) are cached in bounded LRU storage;
    /// streaming messages bypass the historical cache.
    public func precompute(
        markdown: String,
        isStreaming: Bool
    ) -> MarkdownParser.ParseResult {
        if isStreaming {
            cacheMisses += 1
            return FairyMacMarkdownParser.parse(markdown, isStreaming: true)
        }

        let key = MarkdownParseCacheKey(markdown: markdown, isStreaming: false)
        if let hit = parseCache[key] {
            cacheHits += 1
            promote(key)
            return hit
        }

        cacheMisses += 1
        let parsed = FairyMacMarkdownParser.parse(markdown, isStreaming: false)
        store(parsed, forKey: key)
        return parsed
    }

    /// Prewarms settled Markdown messages off the main thread and populates `FairyMacMarkdownCache`
    /// so subsequent `AssistantBubbleRowView.configure` calls render with zero main-thread parse work.
    public func prewarmSettled(markdowns: [String]) async {
        var prepared: [(String, MarkdownParser.ParseResult)] = []
        prepared.reserveCapacity(markdowns.count)
        for markdown in markdowns {
            if Task.isCancelled { return }
            let trimmed = markdown.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { continue }
            let result = precompute(markdown: markdown, isStreaming: false)
            prepared.append((markdown, result))
        }
        guard !prepared.isEmpty, !Task.isCancelled else { return }
        await MainActor.run {
            for (markdown, result) in prepared {
                FairyMacMarkdownCache.shared.storeSettled(result, for: markdown)
            }
        }
    }

    public func resetStats() {
        cacheHits = 0
        cacheMisses = 0
    }

    public func clearCache() async {
        parseCache.removeAll(keepingCapacity: false)
        lruOrder.removeAll(keepingCapacity: false)
        cacheHits = 0
        cacheMisses = 0
        await MainActor.run {
            FairyMacMarkdownCache.shared.clearAll()
        }
    }

    public func cacheCount() -> Int {
        parseCache.count
    }

    private func promote(_ key: MarkdownParseCacheKey) {
        if let idx = lruOrder.firstIndex(of: key) {
            lruOrder.remove(at: idx)
        }
        lruOrder.append(key)
    }

    private func store(_ value: MarkdownParser.ParseResult, forKey key: MarkdownParseCacheKey) {
        parseCache[key] = value
        promote(key)
        if lruOrder.count > maxCacheEntries {
            let overflow = lruOrder.count - maxCacheEntries
            for oldKey in lruOrder.prefix(overflow) {
                parseCache.removeValue(forKey: oldKey)
            }
            lruOrder.removeFirst(overflow)
        }
    }
}
