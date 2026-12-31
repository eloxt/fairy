import Foundation

// MARK: - Markdown Link Safety

public enum MarkdownBlockParser {
    private static let blockedLinkSchemes: Set<String> = [
        "javascript",
        "data",
        "vbscript",
        "file",
    ]

    /// Validates whether a Markdown link destination uses a safe URL scheme.
    /// Rejects `javascript:`, `data:`, `vbscript:`, `file:` (even with whitespace/control chars or mixed case).
    public static func isSafeLinkDestination(_ raw: String) -> Bool {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }

        // Strip ASCII control characters and whitespace before inspecting scheme.
        let sanitized = trimmed.unicodeScalars.filter { scalar in
            scalar.value > 0x20 && scalar.value != 0x7F
        }
        let compact = String(String.UnicodeScalarView(sanitized)).lowercased()

        if let colon = compact.firstIndex(of: ":") {
            let beforeColon = compact[compact.startIndex..<colon]
            // Relative path containing `/` or `?` or `#` before `:` has no scheme.
            if !beforeColon.contains("/") && !beforeColon.contains("?") && !beforeColon.contains("#") {
                if blockedLinkSchemes.contains(String(beforeColon)) {
                    return false
                }
                // Allow http, https, mailto, tel, fairy
                let allowedSchemes: Set<String> = ["http", "https", "mailto", "tel", "fairy"]
                return allowedSchemes.contains(String(beforeColon))
            }
        }
        return true
    }
}

// MARK: - StreamPacer (33ms Coalescing / Throttling)

/// Deterministic pure state machine for 33ms (~30Hz) SSE delta coalescing.
public struct StreamPacerEngine: Sendable, Equatable {
    public let intervalSeconds: TimeInterval
    public private(set) var bufferedText: String = ""
    public private(set) var lastEmitTime: TimeInterval?

    public init(intervalSeconds: TimeInterval = 0.033) {
        self.intervalSeconds = max(0.001, intervalSeconds)
    }

    /// Feeds a delta at `timestamp`. Returns coalesced text immediately if enough time
    /// has elapsed since the previous emit, or `nil` while coalescing inside the window.
    public mutating func receive(_ delta: String, at timestamp: TimeInterval) -> String? {
        guard !delta.isEmpty else { return nil }
        bufferedText += delta
        if let last = lastEmitTime, (timestamp - last) < intervalSeconds {
            return nil
        }
        return flush(at: timestamp)
    }

    /// Flushes any pending coalesced text immediately (e.g. on timer fire or SSE `done`).
    public mutating func flush(at timestamp: TimeInterval) -> String? {
        guard !bufferedText.isEmpty else { return nil }
        let out = bufferedText
        bufferedText.removeAll(keepingCapacity: true)
        lastEmitTime = timestamp
        return out
    }
}

/// Async actor wrapper around `StreamPacerEngine` for live SSE streaming consumers.
public actor StreamPacer {
    public let intervalNanoseconds: UInt64
    private var engine: StreamPacerEngine
    private let onEmit: @Sendable (String) async -> Void
    private var pendingFlushTask: Task<Void, Never>?

    public init(
        intervalSeconds: TimeInterval = 0.033,
        onEmit: @escaping @Sendable (String) async -> Void
    ) {
        self.engine = StreamPacerEngine(intervalSeconds: intervalSeconds)
        self.intervalNanoseconds = UInt64(max(1, intervalSeconds * 1_000_000_000))
        self.onEmit = onEmit
    }

    public func push(_ delta: String) async {
        let now = Date().timeIntervalSinceReferenceDate
        if let immediate = engine.receive(delta, at: now) {
            pendingFlushTask?.cancel()
            pendingFlushTask = nil
            await onEmit(immediate)
            return
        }

        if pendingFlushTask == nil {
            let delay = intervalNanoseconds
            pendingFlushTask = Task { [weak self] in
                try? await Task.sleep(nanoseconds: delay)
                guard !Task.isCancelled else { return }
                await self?.flush()
            }
        }
    }

    public func flush() async {
        pendingFlushTask?.cancel()
        pendingFlushTask = nil
        let now = Date().timeIntervalSinceReferenceDate
        if let out = engine.flush(at: now) {
            await onEmit(out)
        }
    }
}
