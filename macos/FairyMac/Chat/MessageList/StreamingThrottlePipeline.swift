import AppKit
import FairyCore
import Foundation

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

/// Cache key for precomputed Markdown blocks keyed by
/// `(messageID, blockIndex, contentHash, isStreaming, widthBucket, isDark)`.
public struct MarkdownBlockCacheKey: Hashable, Sendable {
    public let messageID: String
    public let blockIndex: Int
    public let contentHash: UInt64
    public let isStreaming: Bool
    public let widthBucket: Int
    public let isDark: Bool

    public init(
        messageID: String,
        blockIndex: Int,
        contentHash: UInt64,
        isStreaming: Bool,
        width: CGFloat,
        isDark: Bool
    ) {
        self.messageID = messageID
        self.blockIndex = blockIndex
        self.contentHash = contentHash
        self.isStreaming = isStreaming
        self.widthBucket = max(1, Int((width / 4.0).rounded()))
        self.isDark = isDark
    }
}

/// Precomputed render block delivered from the background `MarkdownPrecomputeActor` to AppKit rows.
public struct PrecomputedMarkdownBlock: Sendable, Equatable, Identifiable {
    public let id: String
    public let blockIndex: Int
    public let block: MarkdownBlock
    public let estimatedHeight: CGFloat
    public let highlightedCodeTokens: [HighlightToken]?

    public init(
        id: String,
        blockIndex: Int,
        block: MarkdownBlock,
        estimatedHeight: CGFloat,
        highlightedCodeTokens: [HighlightToken]? = nil
    ) {
        self.id = id
        self.blockIndex = blockIndex
        self.block = block
        self.estimatedHeight = estimatedHeight
        self.highlightedCodeTokens = highlightedCodeTokens
    }
}

/// Background actor consuming `FairyCore.MarkdownBlockParser` and `FairyCore.NativeHighlighter`
/// with block-level LRU caching so closed historical blocks require zero re-parsing and
/// streaming bubbles incrementally update only the active trailing block.
public actor MarkdownPrecomputeActor {
    public static let shared = MarkdownPrecomputeActor()

    private var blockCache: [MarkdownBlockCacheKey: PrecomputedMarkdownBlock] = [:]
    private var incrementalStates: [String: IncrementalMarkdownState] = [:]
    private var incrementalStateOrder: [String] = []
    private var lruKeys: [MarkdownBlockCacheKey] = []
    private let maxCacheEntries: Int
    private let maxIncrementalStates: Int

    public init(maxCacheEntries: Int = 1024, maxIncrementalStates: Int = 64) {
        self.maxCacheEntries = max(64, maxCacheEntries)
        self.maxIncrementalStates = max(8, maxIncrementalStates)
    }

    public func precompute(
        messageID: String,
        markdown: String,
        isStreaming: Bool,
        width: CGFloat,
        isDark: Bool
    ) -> [PrecomputedMarkdownBlock] {
        var state = incrementalStates[messageID] ?? IncrementalMarkdownState()
        state.update(fullText: markdown)
        if !isStreaming {
            state.finalize()
        }
        let blocks = state.allBlocks
        if isStreaming {
            storeIncrementalState(state, for: messageID)
        } else {
            evictIncrementalState(for: messageID)
        }
        var results: [PrecomputedMarkdownBlock] = []
        results.reserveCapacity(blocks.count)

        for (index, block) in blocks.enumerated() {
            let blockIsStreaming = isStreaming && (index == blocks.count - 1)
            let key = MarkdownBlockCacheKey(
                messageID: messageID,
                blockIndex: index,
                contentHash: block.contentHash,
                isStreaming: blockIsStreaming,
                width: width,
                isDark: isDark
            )
            if let hit = blockCache[key] {
                results.append(hit)
                continue
            }

            let tokens: [HighlightToken]?
            if case .codeBlock(let lang, let code, _) = block.kind {
                tokens = NativeHighlighter.highlight(code, language: lang)
            } else {
                tokens = nil
            }

            let estimated = Self.estimateHeight(for: block, width: max(120, width))
            let computed = PrecomputedMarkdownBlock(
                id: block.id,
                blockIndex: index,
                block: block,
                estimatedHeight: estimated,
                highlightedCodeTokens: tokens
            )
            store(computed, forKey: key)
            results.append(computed)
        }

        return results
    }

    public func clearCache() {
        blockCache.removeAll()
        incrementalStates.removeAll()
        incrementalStateOrder.removeAll()
        lruKeys.removeAll()
    }

    public func cacheCount() -> Int {
        blockCache.count
    }

    public func incrementalStateCount() -> Int {
        incrementalStates.count
    }

    public func evictIncrementalState(for messageID: String) {
        incrementalStates.removeValue(forKey: messageID)
        incrementalStateOrder.removeAll { $0 == messageID }
    }

    private func storeIncrementalState(_ state: IncrementalMarkdownState, for messageID: String) {
        incrementalStates[messageID] = state
        incrementalStateOrder.removeAll { $0 == messageID }
        incrementalStateOrder.append(messageID)
        if incrementalStateOrder.count > maxIncrementalStates {
            let overflow = incrementalStateOrder.count - maxIncrementalStates
            for evictedID in incrementalStateOrder.prefix(overflow) {
                incrementalStates.removeValue(forKey: evictedID)
            }
            incrementalStateOrder.removeFirst(overflow)
        }
    }

    private func store(_ value: PrecomputedMarkdownBlock, forKey key: MarkdownBlockCacheKey) {
        blockCache[key] = value
        lruKeys.append(key)
        if lruKeys.count > maxCacheEntries {
            let overflow = lruKeys.count - maxCacheEntries
            for oldKey in lruKeys.prefix(overflow) {
                blockCache.removeValue(forKey: oldKey)
            }
            lruKeys.removeFirst(overflow)
        }
    }

    private static func estimateHeight(for block: MarkdownBlock, width: CGFloat) -> CGFloat {
        let charsPerLine = max(18.0, Double(width) / 7.5)
        switch block.kind {
        case .heading(let level, _):
            let lines = max(1, Int(ceil(Double(block.rawSlice.count) / charsPerLine)))
            let lineHeight: CGFloat = level <= 2 ? 26 : 22
            return CGFloat(lines) * lineHeight + 6
        case .paragraph:
            let lines = max(1, Int(ceil(Double(block.rawSlice.count) / charsPerLine)))
            return CGFloat(lines) * 20 + 4
        case .list(_, _, let items):
            let totalLines = items.reduce(0) { acc, item in
                let textCount = max(1, item.inlines.count * 12)
                return acc + max(1, Int(ceil(Double(textCount) / charsPerLine)))
            }
            return CGFloat(max(1, totalLines)) * 20 + 6
        case .blockquote(let inner):
            let innerH = inner.reduce(CGFloat(0)) { $0 + estimateHeight(for: $1, width: max(100, width - 20)) }
            return max(24, innerH + 8)
        case .codeBlock(_, let code, _):
            let lineCount = max(1, code.split(separator: "\n", omittingEmptySubsequences: false).count)
            return 34 + CGFloat(lineCount) * 19 + 16
        case .table(_, _, let rows):
            return 36 + CGFloat(max(1, rows.count)) * 30 + 16
        case .thematicBreak:
            return 16
        }
    }
}
