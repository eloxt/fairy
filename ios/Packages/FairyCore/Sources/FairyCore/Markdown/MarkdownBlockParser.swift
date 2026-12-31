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

    // MARK: - Pure Single Markdown Table Detection

    /// Strictly determines whether `markdown` consists solely of a single standalone GFM table
    /// (header row + delimiter row + 0 or more body rows) with no surrounding prose, headings,
    /// lists, blockquotes, fenced code, HTML blocks, or multiple tables.
    public static func isPureSingleMarkdownTable(_ markdown: String) -> Bool {
        guard !markdown.isEmpty else { return false }

        // 1. Normalize CRLF / CR -> LF and trim leading/trailing blank lines.
        let normalized = markdown
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
        let rawLines = normalized.split(separator: "\n", omittingEmptySubsequences: false)

        guard let firstIndex = rawLines.firstIndex(where: { !isBlankLine($0) }),
              let lastIndex = rawLines.lastIndex(where: { !isBlankLine($0) }) else {
            return false
        }

        let lines = rawLines[firstIndex ... lastIndex]
        // 2. Require at least 2 lines: header row + delimiter row (body rows >= 0).
        guard lines.count >= 2 else { return false }

        // 3 & 4. Forbid internal blank lines, CommonMark indented code prefixes (4+ spaces or leading tab),
        // and non-table block prefixes on EVERY line (header, delimiter, and all body rows).
        for line in lines {
            if isBlankLine(line) {
                return false
            }
            if hasIndentedCodePrefix(line) {
                return false
            }
            if hasForbiddenNonTableBlockPrefix(line) {
                return false
            }
        }

        let headerIndex = lines.startIndex
        let delimiterIndex = lines.index(after: headerIndex)

        // 5. Reject headers containing pipe-crossing delimited LaTeX math (e.g. \(P(A | B)\), $$a | b$$, \[a | b\])
        // before parsing header cells so upstream MathContext placeholder substitution cannot diverge from cmark-gfm.
        if containsDelimitedMathWithPipe(in: lines[headerIndex]) {
            return false
        }

        // Valid header row (line 0).
        guard let header = parseTableRowCells(lines[headerIndex]), !header.cells.isEmpty else {
            return false
        }
        if header.cells.count == 1 && !header.hasExplicitOuterPipes {
            return false
        }

        // 6. Valid delimiter row (line 1): exact column count match and every cell matches `^:?-{1,}:?$`.
        guard let delimiter = parseTableRowCells(lines[delimiterIndex]),
              delimiter.cells.count == header.cells.count else {
            return false
        }
        if delimiter.cells.count == 1 && !delimiter.hasExplicitOuterPipes {
            return false
        }
        for cell in delimiter.cells {
            if !isValidTableDelimiterCell(cell) {
                return false
            }
        }

        // 7. Valid body rows (lines 2..<count): every body row must contain at least one unescaped `|`.
        var bodyIndex = lines.index(after: delimiterIndex)
        while bodyIndex < lines.endIndex {
            if !containsUnescapedPipe(in: lines[bodyIndex]) {
                return false
            }
            bodyIndex = lines.index(after: bodyIndex)
        }

        return true
    }

    private struct ParsedTableRow {
        let cells: [Substring]
        let hasExplicitOuterPipes: Bool
    }

    private static func isBlankLine(_ line: Substring) -> Bool {
        line.allSatisfy { $0 == " " || $0 == "\t" }
    }

    private static func trimASCIIWhitespace(_ line: Substring) -> Substring {
        var start = line.startIndex
        while start < line.endIndex, line[start] == " " || line[start] == "\t" {
            start = line.index(after: start)
        }
        var end = line.endIndex
        while end > start {
            let prev = line.index(before: end)
            if line[prev] == " " || line[prev] == "\t" {
                end = prev
            } else {
                break
            }
        }
        return line[start ..< end]
    }

    private static func hasIndentedCodePrefix(_ line: Substring) -> Bool {
        var columns = 0
        for ch in line {
            if ch == " " {
                columns += 1
            } else if ch == "\t" {
                columns += 4
            } else {
                break
            }
            if columns >= 4 {
                return true
            }
        }
        return false
    }

    private static func hasForbiddenNonTableBlockPrefix(_ line: Substring) -> Bool {
        // Strip up to 3 leading spaces per CommonMark / GFM block-prefix rules.
        var cursor = line.startIndex
        var strippedSpaces = 0
        while cursor < line.endIndex, strippedSpaces < 3, line[cursor] == " " {
            cursor = line.index(after: cursor)
            strippedSpaces += 1
        }
        let rest = line[cursor...]
        guard let first = rest.first else { return false }

        // Fenced code blocks: ``` or ~~~
        if rest.hasPrefix("```") || rest.hasPrefix("~~~") {
            return true
        }

        // ATX headings: 1..6 `#` followed by space, tab, or end-of-line.
        if first == "#" {
            var hashEnd = rest.startIndex
            var hashCount = 0
            while hashEnd < rest.endIndex, rest[hashEnd] == "#", hashCount < 7 {
                hashEnd = rest.index(after: hashEnd)
                hashCount += 1
            }
            if hashCount >= 1 && hashCount <= 6 {
                if hashEnd == rest.endIndex || rest[hashEnd] == " " || rest[hashEnd] == "\t" {
                    return true
                }
            }
        }

        // Blockquotes: `>`
        if first == ">" {
            return true
        }

        // Unordered list markers: `- `, `* `, `+ ` (space or tab)
        if first == "-" || first == "*" || first == "+" {
            let next = rest.index(after: rest.startIndex)
            if next < rest.endIndex && (rest[next] == " " || rest[next] == "\t") {
                return true
            }
        }

        // Ordered list markers: `\d+[.)] ` (space or tab)
        if first.isASCII && first.isNumber {
            var idx = rest.startIndex
            while idx < rest.endIndex, rest[idx].isASCII && rest[idx].isNumber {
                idx = rest.index(after: idx)
            }
            if idx < rest.endIndex && (rest[idx] == "." || rest[idx] == ")") {
                let afterPunct = rest.index(after: idx)
                if afterPunct < rest.endIndex && (rest[afterPunct] == " " || rest[afterPunct] == "\t") {
                    return true
                }
            }
        }

        // HTML block tags / comments: `<!--`, `<!`, `<?`, `<tag...`, `</tag...`
        if first == "<" {
            let next = rest.index(after: rest.startIndex)
            if next < rest.endIndex {
                let second = rest[next]
                if second == "!" || second == "?" || second == "/" || (second.isASCII && second.isLetter) {
                    return true
                }
            }
        }

        return false
    }

    private static func containsUnescapedPipe(in slice: Substring) -> Bool {
        var consecutiveBackslashes = 0
        var idx = slice.startIndex
        while idx < slice.endIndex {
            let ch = slice[idx]
            if ch == "\\" {
                consecutiveBackslashes += 1
            } else {
                if ch == "|" && (consecutiveBackslashes % 2 == 0) {
                    return true
                }
                consecutiveBackslashes = 0
            }
            idx = slice.index(after: idx)
        }
        return false
    }

    private static func containsDelimitedMathWithPipe(in line: Substring) -> Bool {
        var idx = line.startIndex
        var consecutiveBackslashes = 0

        while idx < line.endIndex {
            let ch = line[idx]
            if ch == "\\" {
                let next = line.index(after: idx)
                if (consecutiveBackslashes % 2 == 0), next < line.endIndex {
                    let delimiter = line[next]
                    if delimiter == "(" || delimiter == "[" {
                        let closingChar: Character = (delimiter == "(") ? ")" : "]"
                        let contentStart = line.index(after: next)
                        if let closeStart = findClosingEscapedMathDelimiter(
                            closingChar,
                            in: line,
                            from: contentStart
                        ) {
                            if containsUnescapedPipe(in: line[contentStart ..< closeStart]) {
                                return true
                            }
                            idx = line.index(closeStart, offsetBy: 2)
                            consecutiveBackslashes = 0
                            continue
                        }
                    }
                }
                consecutiveBackslashes += 1
                idx = next
                continue
            }

            if ch == "$" && (consecutiveBackslashes % 2 == 0) {
                let next = line.index(after: idx)
                if next < line.endIndex && line[next] == "$" {
                    let contentStart = line.index(after: next)
                    if let closeStart = findClosingDoubleDollar(in: line, from: contentStart) {
                        if containsUnescapedPipe(in: line[contentStart ..< closeStart]) {
                            return true
                        }
                        idx = line.index(closeStart, offsetBy: 2)
                        consecutiveBackslashes = 0
                        continue
                    }
                } else if next < line.endIndex, line[next] != " " && line[next] != "\t" {
                    if let closeIdx = findClosingSingleDollar(in: line, from: next) {
                        if containsUnescapedPipe(in: line[next ..< closeIdx]) {
                            return true
                        }
                        idx = line.index(after: closeIdx)
                        consecutiveBackslashes = 0
                        continue
                    }
                }
            }

            consecutiveBackslashes = 0
            idx = line.index(after: idx)
        }

        return false
    }

    private static func findClosingEscapedMathDelimiter(
        _ closingChar: Character,
        in line: Substring,
        from start: Substring.Index
    ) -> Substring.Index? {
        var cursor = start
        var backslashes = 0
        while cursor < line.endIndex {
            let ch = line[cursor]
            if ch == "\\" {
                let next = line.index(after: cursor)
                if (backslashes % 2 == 0), next < line.endIndex, line[next] == closingChar {
                    return cursor
                }
                backslashes += 1
                cursor = next
                continue
            }
            backslashes = 0
            cursor = line.index(after: cursor)
        }
        return nil
    }

    private static func findClosingDoubleDollar(
        in line: Substring,
        from start: Substring.Index
    ) -> Substring.Index? {
        var cursor = start
        var backslashes = 0
        while cursor < line.endIndex {
            let ch = line[cursor]
            if ch == "\\" {
                backslashes += 1
                cursor = line.index(after: cursor)
                continue
            }
            if ch == "$" && (backslashes % 2 == 0) {
                let next = line.index(after: cursor)
                if next < line.endIndex && line[next] == "$" {
                    return cursor
                }
            }
            backslashes = 0
            cursor = line.index(after: cursor)
        }
        return nil
    }

    private static func findClosingSingleDollar(
        in line: Substring,
        from start: Substring.Index
    ) -> Substring.Index? {
        var cursor = start
        var backslashes = 0
        while cursor < line.endIndex {
            let ch = line[cursor]
            if ch == "\\" {
                backslashes += 1
                cursor = line.index(after: cursor)
                continue
            }
            if ch == "$" && (backslashes % 2 == 0) {
                let next = line.index(after: cursor)
                let isDouble = (next < line.endIndex && line[next] == "$")
                if !isDouble, cursor > start {
                    let prev = line[line.index(before: cursor)]
                    let prevIsSpace = (prev == " " || prev == "\t")
                    let nextIsDigit = (next < line.endIndex && line[next].isASCII && line[next].isNumber)
                    if !prevIsSpace && !nextIsDigit {
                        return cursor
                    }
                }
                if isDouble {
                    backslashes = 0
                    cursor = line.index(after: next)
                    continue
                }
            }
            backslashes = 0
            cursor = line.index(after: cursor)
        }
        return nil
    }

    private static func unescapedPipeIndices(in slice: Substring) -> [Substring.Index] {
        var indices: [Substring.Index] = []
        var consecutiveBackslashes = 0
        var idx = slice.startIndex
        while idx < slice.endIndex {
            let ch = slice[idx]
            if ch == "\\" {
                consecutiveBackslashes += 1
            } else {
                if ch == "|" && (consecutiveBackslashes % 2 == 0) {
                    indices.append(idx)
                }
                consecutiveBackslashes = 0
            }
            idx = slice.index(after: idx)
        }
        return indices
    }

    private static func parseTableRowCells(_ line: Substring) -> ParsedTableRow? {
        let trimmed = trimASCIIWhitespace(line)
        guard !trimmed.isEmpty else { return nil }

        let pipes = unescapedPipeIndices(in: trimmed)
        guard !pipes.isEmpty else { return nil }

        let firstIdx = trimmed.startIndex
        let lastIdx = trimmed.index(before: trimmed.endIndex)
        let hasLeadingPipe = pipes.first == firstIdx
        let hasTrailingPipe = pipes.last == lastIdx && (pipes.count > 1 || !hasLeadingPipe)

        // Single bare `|` has zero cells.
        if pipes.count == 1 && hasLeadingPipe && trimmed.count == 1 {
            return nil
        }

        var innerStart = firstIdx
        var innerPipesStart = 0
        if hasLeadingPipe {
            innerStart = trimmed.index(after: firstIdx)
            innerPipesStart = 1
        }

        var innerEnd = trimmed.endIndex
        var innerPipesEnd = pipes.count
        if hasTrailingPipe {
            innerEnd = lastIdx
            innerPipesEnd -= 1
        }

        guard innerStart <= innerEnd else { return nil }

        var cells: [Substring] = []
        var cursor = innerStart
        if innerPipesStart < innerPipesEnd {
            for pIdx in innerPipesStart ..< innerPipesEnd {
                let pipePos = pipes[pIdx]
                cells.append(trimmed[cursor ..< pipePos])
                cursor = trimmed.index(after: pipePos)
            }
        }
        cells.append(trimmed[cursor ..< innerEnd])

        return ParsedTableRow(
            cells: cells,
            hasExplicitOuterPipes: hasLeadingPipe && hasTrailingPipe
        )
    }

    private static func isValidTableDelimiterCell(_ rawCell: Substring) -> Bool {
        let trimmed = trimASCIIWhitespace(rawCell)
        guard !trimmed.isEmpty else { return false }
        var slice = trimmed
        if slice.first == ":" {
            slice = slice.dropFirst()
        }
        if slice.last == ":" {
            slice = slice.dropLast()
        }
        guard !slice.isEmpty else { return false }
        return slice.allSatisfy { $0 == "-" }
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
