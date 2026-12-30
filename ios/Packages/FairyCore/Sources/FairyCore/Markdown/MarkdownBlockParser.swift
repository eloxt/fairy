import Foundation

// MARK: - Markdown AST Types

public enum MarkdownTableAlignment: String, Sendable, Equatable, Hashable {
    case none
    case left
    case center
    case right
}

public indirect enum MarkdownInline: Sendable, Equatable, Hashable {
    case text(String)
    case strong([MarkdownInline])
    case emphasis([MarkdownInline])
    case strikethrough([MarkdownInline])
    case code(String)
    case link(label: [MarkdownInline], destination: String)
    case softBreak
    case hardBreak
}

public struct MarkdownListItem: Sendable, Equatable, Hashable {
    /// Non-nil for GFM task list items (`- [ ]` -> `false`, `- [x]` -> `true`).
    public let checked: Bool?
    /// Nesting indentation level derived from leading spaces/tabs (0 = top level).
    public let indentLevel: Int
    public let inlines: [MarkdownInline]
    public let children: [MarkdownBlock]

    public init(
        checked: Bool? = nil,
        indentLevel: Int = 0,
        inlines: [MarkdownInline],
        children: [MarkdownBlock] = []
    ) {
        self.checked = checked
        self.indentLevel = max(0, indentLevel)
        self.inlines = inlines
        self.children = children
    }
}

public indirect enum MarkdownBlockKind: Sendable, Equatable, Hashable {
    case heading(level: Int, inlines: [MarkdownInline])
    case paragraph(inlines: [MarkdownInline])
    case list(ordered: Bool, startNumber: Int, items: [MarkdownListItem])
    case blockquote(blocks: [MarkdownBlock])
    case codeBlock(language: String?, code: String, isClosed: Bool)
    case table(headers: [[MarkdownInline]], alignments: [MarkdownTableAlignment], rows: [[[MarkdownInline]]])
    case thematicBreak
}

public struct MarkdownBlock: Sendable, Equatable, Hashable, Identifiable {
    public let id: String
    public let contentHash: UInt64
    public let rawSlice: String
    public let kind: MarkdownBlockKind

    public init(id: String, contentHash: UInt64, rawSlice: String, kind: MarkdownBlockKind) {
        self.id = id
        self.contentHash = contentHash
        self.rawSlice = rawSlice
        self.kind = kind
    }
}

// MARK: - Pure Swift GFM Block + Inline Parser

public enum MarkdownBlockParser {
    private static let blockedLinkSchemes: Set<String> = [
        "javascript",
        "data",
        "vbscript",
        "file",
    ]

    /// Parses full GFM markdown text into deterministic `MarkdownBlock` nodes.
    public static func parse(_ markdown: String, startBlockIndex: Int = 0) -> [MarkdownBlock] {
        let normalized = markdown
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
        let lines = normalized.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        return parseLines(lines, startBlockIndex: startBlockIndex)
    }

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

    // MARK: - Block Parsing

    private static func parseLines(_ lines: [String], startBlockIndex: Int) -> [MarkdownBlock] {
        var blocks: [MarkdownBlock] = []
        var i = 0
        var blockIdx = startBlockIndex

        while i < lines.count {
            let line = lines[i]
            let trimmed = line.trimmingCharacters(in: .whitespaces)

            if trimmed.isEmpty {
                i += 1
                continue
            }

            // 1. Fenced code block (``` or ~~~)
            if let fence = parseFenceOpen(trimmed) {
                let startLine = i
                i += 1
                var codeLines: [String] = []
                var closed = false
                while i < lines.count {
                    let candidate = lines[i].trimmingCharacters(in: .whitespaces)
                    if isFenceClose(candidate, marker: fence.marker, minLength: fence.length) {
                        closed = true
                        i += 1
                        break
                    }
                    codeLines.append(lines[i])
                    i += 1
                }
                let rawSlice = lines[startLine..<i].joined(separator: "\n")
                let code = codeLines.joined(separator: "\n")
                blocks.append(makeBlock(index: blockIdx, raw: rawSlice, kind: .codeBlock(language: fence.language, code: code, isClosed: closed)))
                blockIdx += 1
                continue
            }

            // 2. Thematic break (---, ***, ___)
            if isThematicBreak(trimmed) {
                blocks.append(makeBlock(index: blockIdx, raw: line, kind: .thematicBreak))
                blockIdx += 1
                i += 1
                continue
            }

            // 3. ATX Heading (# .. ######)
            if let heading = parseHeading(trimmed) {
                blocks.append(makeBlock(index: blockIdx, raw: line, kind: .heading(level: heading.level, inlines: parseInlines(heading.text))))
                blockIdx += 1
                i += 1
                continue
            }

            // 4. Blockquote (> ...)
            if trimmed.hasPrefix(">") {
                let startLine = i
                var innerLines: [String] = []
                while i < lines.count {
                    let t = lines[i].trimmingCharacters(in: .whitespaces)
                    if t.hasPrefix(">") {
                        var stripped = String(t.dropFirst())
                        if stripped.hasPrefix(" ") {
                            stripped.removeFirst()
                        }
                        innerLines.append(stripped)
                        i += 1
                    } else {
                        break
                    }
                }
                let rawSlice = lines[startLine..<i].joined(separator: "\n")
                let nested = parseLines(innerLines, startBlockIndex: 0)
                blocks.append(makeBlock(index: blockIdx, raw: rawSlice, kind: .blockquote(blocks: nested)))
                blockIdx += 1
                continue
            }

            // 5. GFM Table (header row + separator row)
            if i + 1 < lines.count,
               let alignments = parseTableSeparator(lines[i + 1]),
               looksLikeTableRow(line) {
                let startLine = i
                let headerCells = splitTableRow(line).map { parseInlines($0) }
                i += 2
                var rows: [[[MarkdownInline]]] = []
                while i < lines.count {
                    let rowLine = lines[i]
                    let rowTrimmed = rowLine.trimmingCharacters(in: .whitespaces)
                    if rowTrimmed.isEmpty || !looksLikeTableRow(rowLine) {
                        break
                    }
                    rows.append(splitTableRow(rowLine).map { parseInlines($0) })
                    i += 1
                }
                let rawSlice = lines[startLine..<i].joined(separator: "\n")
                blocks.append(makeBlock(index: blockIdx, raw: rawSlice, kind: .table(headers: headerCells, alignments: alignments, rows: rows)))
                blockIdx += 1
                continue
            }

            // 6. Ordered or unordered list (including GFM task items `- [ ]` / `- [x]`)
            if let firstItem = parseListItemLine(line) {
                let startLine = i
                let ordered = firstItem.ordered
                let startNumber = firstItem.number ?? 1
                var items: [MarkdownListItem] = []

                while i < lines.count {
                    if let parsedItem = parseListItemLine(lines[i]), parsedItem.ordered == ordered {
                        items.append(
                            MarkdownListItem(
                                checked: parsedItem.checked,
                                indentLevel: parsedItem.indentLevel,
                                inlines: parseInlines(parsedItem.content)
                            )
                        )
                        i += 1
                    } else if lines[i].trimmingCharacters(in: .whitespaces).isEmpty {
                        break
                    } else if lines[i].hasPrefix("  ") || lines[i].hasPrefix("\t"), !items.isEmpty {
                        // Continuation line attached to previous list item.
                        let cont = lines[i].trimmingCharacters(in: .whitespaces)
                        let prev = items.removeLast()
                        let combined = prev.inlines + [.softBreak] + parseInlines(cont)
                        items.append(
                            MarkdownListItem(
                                checked: prev.checked,
                                indentLevel: prev.indentLevel,
                                inlines: combined,
                                children: prev.children
                            )
                        )
                        i += 1
                    } else {
                        break
                    }
                }
                let rawSlice = lines[startLine..<i].joined(separator: "\n")
                blocks.append(makeBlock(index: blockIdx, raw: rawSlice, kind: .list(ordered: ordered, startNumber: startNumber, items: items)))
                blockIdx += 1
                continue
            }

            // 7. Paragraph (accumulates until blank line or block boundary)
            let startLine = i
            var paraLines: [String] = []
            while i < lines.count {
                let cur = lines[i]
                let curTrimmed = cur.trimmingCharacters(in: .whitespaces)
                if curTrimmed.isEmpty { break }
                if !paraLines.isEmpty {
                    if parseFenceOpen(curTrimmed) != nil
                        || isThematicBreak(curTrimmed)
                        || parseHeading(curTrimmed) != nil
                        || curTrimmed.hasPrefix(">")
                        || parseListItemLine(cur) != nil {
                        break
                    }
                    if i + 1 < lines.count,
                       parseTableSeparator(lines[i + 1]) != nil,
                       looksLikeTableRow(cur) {
                        break
                    }
                }
                paraLines.append(cur)
                i += 1
            }
            let rawSlice = lines[startLine..<i].joined(separator: "\n")
            let inlines = parseParagraphLines(paraLines)
            blocks.append(makeBlock(index: blockIdx, raw: rawSlice, kind: .paragraph(inlines: inlines)))
            blockIdx += 1
        }

        return blocks
    }

    private static func parseParagraphLines(_ lines: [String]) -> [MarkdownInline] {
        var result: [MarkdownInline] = []
        for (idx, line) in lines.enumerated() {
            let hasHardBreak = line.hasSuffix("  ") || line.hasSuffix("\\")
            let cleanLine: String
            if line.hasSuffix("\\") {
                cleanLine = String(line.dropLast())
            } else {
                cleanLine = line
            }
            result.append(contentsOf: parseInlines(cleanLine))
            if idx + 1 < lines.count {
                result.append(hasHardBreak ? .hardBreak : .softBreak)
            }
        }
        return result
    }

    // MARK: - Inline Parsing

    public static func parseInlines(_ input: String) -> [MarkdownInline] {
        var result: [MarkdownInline] = []
        var buffer = ""
        let chars = Array(input)
        var i = 0

        func flushBuffer() {
            if !buffer.isEmpty {
                result.append(.text(buffer))
                buffer.removeAll(keepingCapacity: true)
            }
        }

        while i < chars.count {
            let ch = chars[i]

            // Backslash escape
            if ch == "\\", i + 1 < chars.count, isEscapable(chars[i + 1]) {
                buffer.append(chars[i + 1])
                i += 2
                continue
            }

            // Inline code (`...`)
            if ch == "`" {
                var tickCount = 0
                while i + tickCount < chars.count, chars[i + tickCount] == "`" {
                    tickCount += 1
                }
                if let closeStart = findClosingTicks(chars: chars, from: i + tickCount, count: tickCount) {
                    flushBuffer()
                    let codeText = String(chars[(i + tickCount)..<closeStart])
                        .trimmingCharacters(in: CharacterSet(charactersIn: " "))
                    result.append(.code(codeText))
                    i = closeStart + tickCount
                    continue
                }
            }

            // Link `[label](destination)`
            if ch == "[" {
                if let link = parseLink(chars: chars, start: i) {
                    flushBuffer()
                    if isSafeLinkDestination(link.destination) {
                        result.append(.link(label: parseInlines(link.label), destination: link.destination))
                    } else {
                        // Unsafe scheme (`javascript:`, `data:`, etc.): degrade to plain text.
                        result.append(contentsOf: parseInlines(link.label))
                    }
                    i = link.nextIndex
                    continue
                }
            }

            // Strong `**...**` or `__...__`
            if (ch == "*" || ch == "_"), i + 1 < chars.count, chars[i + 1] == ch {
                if let close = findDoubleDelimiter(chars: chars, from: i + 2, delimiter: ch) {
                    flushBuffer()
                    let inner = String(chars[(i + 2)..<close])
                    result.append(.strong(parseInlines(inner)))
                    i = close + 2
                    continue
                }
            }

            // Strikethrough `~~...~~`
            if ch == "~", i + 1 < chars.count, chars[i + 1] == "~" {
                if let close = findDoubleDelimiter(chars: chars, from: i + 2, delimiter: "~") {
                    flushBuffer()
                    let inner = String(chars[(i + 2)..<close])
                    result.append(.strikethrough(parseInlines(inner)))
                    i = close + 2
                    continue
                }
            }

            // Emphasis `*...*` or `_..._`
            if ch == "*" || ch == "_" {
                if let close = findSingleDelimiter(chars: chars, from: i + 1, delimiter: ch) {
                    flushBuffer()
                    let inner = String(chars[(i + 1)..<close])
                    result.append(.emphasis(parseInlines(inner)))
                    i = close + 1
                    continue
                }
            }

            buffer.append(ch)
            i += 1
        }

        flushBuffer()
        return result
    }

    // MARK: - Block Detectors

    private static func parseFenceOpen(_ trimmed: String) -> (marker: Character, length: Int, language: String?)? {
        guard let first = trimmed.first, first == "`" || first == "~" else { return nil }
        let count = trimmed.prefix(while: { $0 == first }).count
        guard count >= 3 else { return nil }
        let rest = String(trimmed.dropFirst(count)).trimmingCharacters(in: .whitespaces)
        // Backtick info strings cannot contain backticks.
        if first == "`" && rest.contains("`") { return nil }
        let lang = rest.split(separator: " ").first.map(String.init)
        return (first, count, (lang?.isEmpty ?? true) ? nil : lang)
    }

    private static func isFenceClose(_ trimmed: String, marker: Character, minLength: Int) -> Bool {
        guard !trimmed.isEmpty, trimmed.allSatisfy({ $0 == marker }) else { return false }
        return trimmed.count >= minLength
    }

    private static func isThematicBreak(_ trimmed: String) -> Bool {
        let stripped = trimmed.filter { $0 != " " && $0 != "\t" }
        guard stripped.count >= 3, let first = stripped.first else { return false }
        guard first == "-" || first == "*" || first == "_" else { return false }
        return stripped.allSatisfy { $0 == first }
    }

    private static func parseHeading(_ trimmed: String) -> (level: Int, text: String)? {
        let hashes = trimmed.prefix(while: { $0 == "#" }).count
        guard hashes >= 1 && hashes <= 6 else { return nil }
        let after = trimmed.dropFirst(hashes)
        guard after.isEmpty || after.first == " " || after.first == "\t" else { return nil }
        var text = after.trimmingCharacters(in: .whitespaces)
        // Trim optional closing `#` sequence preceded by space.
        if text.hasSuffix("#") {
            let trimmedRight = text.reversed().drop(while: { $0 == "#" })
            if trimmedRight.first == " " {
                text = String(trimmedRight.reversed()).trimmingCharacters(in: .whitespaces)
            }
        }
        return (hashes, text)
    }

    private static func looksLikeTableRow(_ line: String) -> Bool {
        line.contains("|")
    }

    private static func splitTableRow(_ line: String) -> [String] {
        var trimmed = line.trimmingCharacters(in: .whitespaces)
        if trimmed.hasPrefix("|") { trimmed.removeFirst() }
        if trimmed.hasSuffix("|") { trimmed.removeLast() }
        return trimmed.split(separator: "|", omittingEmptySubsequences: false)
            .map { $0.trimmingCharacters(in: .whitespaces) }
    }

    private static func parseTableSeparator(_ line: String) -> [MarkdownTableAlignment]? {
        guard line.contains("|") && line.contains("-") else { return nil }
        let cells = splitTableRow(line)
        guard !cells.isEmpty else { return nil }
        var alignments: [MarkdownTableAlignment] = []
        for cell in cells {
            guard !cell.isEmpty else { return nil }
            let leftColon = cell.hasPrefix(":")
            let rightColon = cell.hasSuffix(":")
            let core = cell.trimmingCharacters(in: CharacterSet(charactersIn: ":"))
            guard core.count >= 3, core.allSatisfy({ $0 == "-" }) else { return nil }
            switch (leftColon, rightColon) {
            case (true, true): alignments.append(.center)
            case (true, false): alignments.append(.left)
            case (false, true): alignments.append(.right)
            case (false, false): alignments.append(.none)
            }
        }
        return alignments
    }

    private static func parseListItemLine(
        _ line: String
    ) -> (ordered: Bool, number: Int?, checked: Bool?, indentLevel: Int, content: String)? {
        var leadingSpaces = 0
        for ch in line {
            if ch == " " {
                leadingSpaces += 1
            } else if ch == "\t" {
                leadingSpaces += 2
            } else {
                break
            }
        }
        let indentLevel = leadingSpaces / 2
        let trimmed = line.trimmingCharacters(in: .whitespaces)
        // Unordered: `- `, `* `, `+ `
        if let first = trimmed.first, (first == "-" || first == "*" || first == "+"),
           trimmed.count >= 2, trimmed[trimmed.index(after: trimmed.startIndex)] == " " {
            let rest = String(trimmed.dropFirst(2))
            let task = extractTaskPrefix(rest)
            return (false, nil, task.checked, indentLevel, task.content)
        }
        // Ordered: `1. ` or `1) `
        let digits = trimmed.prefix(while: { $0.isNumber })
        if !digits.isEmpty, digits.count <= 9, let num = Int(digits) {
            let afterDigits = trimmed.dropFirst(digits.count)
            if let punct = afterDigits.first, (punct == "." || punct == ")"),
               afterDigits.count >= 2 {
                let afterPunct = afterDigits.dropFirst()
                if afterPunct.first == " " {
                    let rest = String(afterPunct.dropFirst())
                    let task = extractTaskPrefix(rest)
                    return (true, num, task.checked, indentLevel, task.content)
                }
            }
        }
        return nil
    }

    private static func extractTaskPrefix(_ text: String) -> (checked: Bool?, content: String) {
        if text.hasPrefix("[ ] ") {
            return (false, String(text.dropFirst(4)))
        }
        if text.hasPrefix("[x] ") || text.hasPrefix("[X] ") {
            return (true, String(text.dropFirst(4)))
        }
        return (nil, text)
    }

    // MARK: - Inline Helpers

    private static func isEscapable(_ ch: Character) -> Bool {
        "\\`*_{}[]()#+-.!~|".contains(ch)
    }

    private static func findClosingTicks(chars: [Character], from start: Int, count: Int) -> Int? {
        var i = start
        while i < chars.count {
            if chars[i] == "`" {
                var run = 0
                while i + run < chars.count, chars[i + run] == "`" {
                    run += 1
                }
                if run == count {
                    return i
                }
                i += run
            } else {
                i += 1
            }
        }
        return nil
    }

    private static func findDoubleDelimiter(chars: [Character], from start: Int, delimiter: Character) -> Int? {
        var i = start
        while i + 1 < chars.count {
            if chars[i] == "\\", i + 1 < chars.count {
                i += 2
                continue
            }
            if chars[i] == delimiter && chars[i + 1] == delimiter && i > start {
                return i
            }
            i += 1
        }
        return nil
    }

    private static func findSingleDelimiter(chars: [Character], from start: Int, delimiter: Character) -> Int? {
        var i = start
        while i < chars.count {
            if chars[i] == "\\", i + 1 < chars.count {
                i += 2
                continue
            }
            if chars[i] == delimiter && i > start {
                return i
            }
            i += 1
        }
        return nil
    }

    private static func parseLink(chars: [Character], start: Int) -> (label: String, destination: String, nextIndex: Int)? {
        guard start < chars.count, chars[start] == "[" else { return nil }
        var i = start + 1
        var depth = 1
        while i < chars.count && depth > 0 {
            if chars[i] == "\\", i + 1 < chars.count {
                i += 2
                continue
            }
            if chars[i] == "[" { depth += 1 }
            else if chars[i] == "]" { depth -= 1 }
            if depth > 0 { i += 1 }
        }
        guard depth == 0 else { return nil }
        let labelEnd = i
        guard labelEnd + 1 < chars.count, chars[labelEnd + 1] == "(" else { return nil }

        var j = labelEnd + 2
        var parenDepth = 1
        while j < chars.count && parenDepth > 0 {
            if chars[j] == "\\", j + 1 < chars.count {
                j += 2
                continue
            }
            if chars[j] == "(" { parenDepth += 1 }
            else if chars[j] == ")" { parenDepth -= 1 }
            if parenDepth > 0 { j += 1 }
        }
        guard parenDepth == 0 else { return nil }

        let label = String(chars[(start + 1)..<labelEnd])
        let dest = String(chars[(labelEnd + 2)..<j]).trimmingCharacters(in: .whitespacesAndNewlines)
        return (label, dest, j + 1)
    }

    // MARK: - Block Identity & Hashing

    static func fnv1a64(_ string: String) -> UInt64 {
        var hash: UInt64 = 0xcbf29ce484222325
        for byte in string.utf8 {
            hash ^= UInt64(byte)
            hash = hash &* 0x100000001b3
        }
        return hash
    }

    private static func makeBlock(index: Int, raw: String, kind: MarkdownBlockKind) -> MarkdownBlock {
        let hash = fnv1a64(raw)
        return MarkdownBlock(
            id: "b\(index)-\(String(hash, radix: 16))",
            contentHash: hash,
            rawSlice: raw,
            kind: kind
        )
    }
}

// MARK: - Incremental Streaming Markdown State

/// Streaming-optimized incremental Markdown parser state.
/// When text grows monotonically via SSE deltas, earlier finalized blocks are NEVER re-parsed
/// and keep 100% identical `id` and `contentHash` values; only the active trailing slice is re-parsed.
public struct IncrementalMarkdownState: Sendable, Equatable {
    public private(set) var sourceText: String = ""
    public private(set) var finalizedPrefix: String = ""
    public private(set) var finalizedBlocks: [MarkdownBlock] = []
    public private(set) var trailingBlocks: [MarkdownBlock] = []
    /// Diagnostic counter incremented only when parsing the active suffix (for testing O(1) prefix preservation).
    public private(set) var parseGeneration: Int = 0

    public init() {}

    public var allBlocks: [MarkdownBlock] {
        finalizedBlocks + trailingBlocks
    }

    /// Updates state with the latest cumulative markdown string from SSE deltas.
    public mutating func update(fullText: String) {
        let normalized = fullText
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")

        if normalized == sourceText {
            return
        }

        // If fullText no longer begins with our finalized prefix (edit/reset), fall back cleanly to full parse.
        if !normalized.hasPrefix(finalizedPrefix) {
            finalizedPrefix = ""
            finalizedBlocks = []
            trailingBlocks = []
        }

        sourceText = normalized
        parseGeneration += 1

        let suffix = String(normalized.dropFirst(finalizedPrefix.count))
        let parsedSuffix = MarkdownBlockParser.parse(suffix, startBlockIndex: finalizedBlocks.count)

        if parsedSuffix.count <= 1 {
            trailingBlocks = parsedSuffix
            return
        }

        // Promote all completed blocks except the last active block into finalizedBlocks,
        // provided the prefix slice can be advanced cleanly at the last block's boundary.
        let promoteCount = parsedSuffix.count - 1
        let promoted = Array(parsedSuffix.prefix(promoteCount))
        let activeTail = parsedSuffix.last!

        if let tailRange = suffix.range(of: activeTail.rawSlice, options: .backwards) {
            let newFinalizedChunk = String(suffix[suffix.startIndex..<tailRange.lowerBound])
            finalizedPrefix += newFinalizedChunk
            finalizedBlocks.append(contentsOf: promoted)
            trailingBlocks = [
                MarkdownBlock(
                    id: "b\(finalizedBlocks.count)-\(String(activeTail.contentHash, radix: 16))",
                    contentHash: activeTail.contentHash,
                    rawSlice: activeTail.rawSlice,
                    kind: activeTail.kind
                )
            ]
        } else {
            trailingBlocks = parsedSuffix
        }
    }

    /// Marks the stream as finished, promoting all remaining trailing blocks to finalized.
    public mutating func finalize() {
        guard !trailingBlocks.isEmpty else { return }
        finalizedBlocks.append(contentsOf: trailingBlocks)
        trailingBlocks = []
        finalizedPrefix = sourceText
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
