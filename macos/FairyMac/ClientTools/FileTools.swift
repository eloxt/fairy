import Compression
import CryptoKit
import Darwin
import FairyCore
import Foundation
import ImageIO
import os
import PDFKit

// MARK: - Text Truncation, Unified Diff & Glob Utilities

public struct UnifiedDiffResult: Sendable, Equatable {
    public let linesAdded: Int
    public let linesRemoved: Int
    public let diffTotalLines: Int
    public let diffPreview: String

    public init(
        linesAdded: Int = 0,
        linesRemoved: Int = 0,
        diffTotalLines: Int = 0,
        diffPreview: String = ""
    ) {
        self.linesAdded = linesAdded
        self.linesRemoved = linesRemoved
        self.diffTotalLines = diffTotalLines
        self.diffPreview = diffPreview
    }
}

/// Shared text truncation (30% head / 70% tail), unified diff generation, 3-level edit matching,
/// and `**` doublestar glob matching aligned 1:1 with `desktop/clienttools/diff.go` & `files.go`.
public enum FileTextUtilities {
    public static let maxDiffPreviewLines = 80
    public static let maxDiffPreviewLineRunes = 512
    public static let maxDiffPreviewBytes = 32 * 1024
    public static let maxLocalOutputRunes = 30_000
    public static let maxLocalRawOutputRunes = 160_000
    public static let headPercent = 30
    public static let absentFileHashSentinel = "__absent__"

    /// Truncates `text` safely on Unicode scalar boundaries keeping 30% head and 70% tail.
    public static func truncateUTF83070(_ text: String, maxRunes: Int = maxLocalOutputRunes) -> (text: String, truncated: Bool) {
        let effectiveMax = maxRunes > 0 ? maxRunes : maxLocalOutputRunes
        let scalars = Array(text.unicodeScalars)
        if scalars.count <= effectiveMax {
            return (text, false)
        }
        let headLen = max(1, (effectiveMax * headPercent) / 100)
        let tailLen = max(1, effectiveMax - headLen)
        let omitted = max(0, scalars.count - headLen - tailLen)
        let headStr = String(String.UnicodeScalarView(scalars.prefix(headLen)))
        let tailStr = String(String.UnicodeScalarView(scalars.suffix(tailLen)))
        let marker = "\n\n...[omitted \(omitted) characters, preserving 30% head and 70% tail]...\n\n"
        return (headStr + marker + tailStr, true)
    }

    public static func sha256Hex(_ data: Data) -> String {
        let digest = SHA256.hash(data: data)
        return digest.map { String(format: "%02x", $0) }.joined()
    }

    // MARK: - Unified Diff

    private enum DiffOpKind {
        case equal
        case delete
        case insert
    }

    private struct DiffOp {
        let kind: DiffOpKind
        let line: String
    }

    public static func computeUnifiedDiff(relPath: String, oldText: String, newText: String) -> UnifiedDiffResult {
        let oldLines = splitDiffLines(oldText)
        let newLines = splitDiffLines(newText)
        if oldLines.isEmpty && newLines.isEmpty {
            return UnifiedDiffResult()
        }

        let ops = diffLines(oldLines, newLines)
        var added = 0
        var removed = 0
        for op in ops {
            switch op.kind {
            case .insert: added += 1
            case .delete: removed += 1
            case .equal: break
            }
        }
        if added == 0 && removed == 0 {
            return UnifiedDiffResult()
        }

        let contextRadius = 3
        var keep = [Bool](repeating: false, count: ops.count)
        for (i, op) in ops.enumerated() where op.kind != .equal {
            let lo = max(0, i - contextRadius)
            let hi = min(ops.count - 1, i + contextRadius)
            for j in lo...hi {
                keep[j] = true
            }
        }

        var outLines: [String] = []
        if !relPath.isEmpty {
            outLines.append("--- a/\(relPath)")
            outLines.append("+++ b/\(relPath)")
        }

        var oldLineNo = 1
        var newLineNo = 1
        var i = 0
        while i < ops.count {
            if !keep[i] {
                if ops[i].kind == .equal || ops[i].kind == .delete { oldLineNo += 1 }
                if ops[i].kind == .equal || ops[i].kind == .insert { newLineNo += 1 }
                i += 1
                continue
            }

            let hunkOldStart = oldLineNo
            let hunkNewStart = newLineNo
            var hunkOldCount = 0
            var hunkNewCount = 0
            var hunkBody: [String] = []

            while i < ops.count && keep[i] {
                let op = ops[i]
                switch op.kind {
                case .equal:
                    hunkBody.append(" " + op.line)
                    oldLineNo += 1
                    newLineNo += 1
                    hunkOldCount += 1
                    hunkNewCount += 1
                case .delete:
                    hunkBody.append("-" + op.line)
                    oldLineNo += 1
                    hunkOldCount += 1
                case .insert:
                    hunkBody.append("+" + op.line)
                    newLineNo += 1
                    hunkNewCount += 1
                }
                i += 1
            }

            outLines.append("@@ -\(hunkOldStart),\(hunkOldCount) +\(hunkNewStart),\(hunkNewCount) @@")
            outLines.append(contentsOf: hunkBody)
        }

        let totalLines = outLines.count
        let lineCountTruncated = totalLines > maxDiffPreviewLines
        let previewLines = lineCountTruncated ? Array(outLines.prefix(maxDiffPreviewLines)) : outLines
        let preview = buildBoundedDiffPreview(previewLines, lineCountTruncated: lineCountTruncated)

        return UnifiedDiffResult(
            linesAdded: added,
            linesRemoved: removed,
            diffTotalLines: totalLines,
            diffPreview: preview
        )
    }

    private static func splitDiffLines(_ text: String) -> [String] {
        guard !text.isEmpty else { return [] }
        let norm = text.replacingOccurrences(of: "\r\n", with: "\n")
        var lines = norm.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        if lines.last == "" {
            lines.removeLast()
        }
        return lines
    }

    private static func diffLines(_ a: [String], _ b: [String]) -> [DiffOp] {
        var prefix = 0
        while prefix < a.count && prefix < b.count && a[prefix] == b[prefix] {
            prefix += 1
        }
        var suffix = 0
        while suffix < a.count - prefix
            && suffix < b.count - prefix
            && a[a.count - 1 - suffix] == b[b.count - 1 - suffix]
        {
            suffix += 1
        }

        let midA = Array(a[prefix..<(a.count - suffix)])
        let midB = Array(b[prefix..<(b.count - suffix)])

        var ops: [DiffOp] = []
        ops.reserveCapacity(a.count + b.count)
        for i in 0..<prefix {
            ops.append(DiffOp(kind: .equal, line: a[i]))
        }

        let maxDPCells = 2_000_000
        if midA.isEmpty {
            ops.append(contentsOf: midB.map { DiffOp(kind: .insert, line: $0) })
        } else if midB.isEmpty {
            ops.append(contentsOf: midA.map { DiffOp(kind: .delete, line: $0) })
        } else if midA.count * midB.count > maxDPCells {
            ops.append(contentsOf: midA.map { DiffOp(kind: .delete, line: $0) })
            ops.append(contentsOf: midB.map { DiffOp(kind: .insert, line: $0) })
        } else {
            ops.append(contentsOf: lcsDiff(midA, midB))
        }

        for i in (a.count - suffix)..<a.count {
            ops.append(DiffOp(kind: .equal, line: a[i]))
        }
        return ops
    }

    private static func lcsDiff(_ a: [String], _ b: [String]) -> [DiffOp] {
        let n = a.count
        let m = b.count
        var dp = Array(repeating: Array(repeating: 0, count: m + 1), count: n + 1)
        for i in stride(from: n - 1, through: 0, by: -1) {
            for j in stride(from: m - 1, through: 0, by: -1) {
                if a[i] == b[j] {
                    dp[i][j] = dp[i + 1][j + 1] + 1
                } else {
                    dp[i][j] = max(dp[i + 1][j], dp[i][j + 1])
                }
            }
        }
        var ops: [DiffOp] = []
        var i = 0
        var j = 0
        while i < n && j < m {
            if a[i] == b[j] {
                ops.append(DiffOp(kind: .equal, line: a[i]))
                i += 1
                j += 1
            } else if dp[i + 1][j] >= dp[i][j + 1] {
                ops.append(DiffOp(kind: .delete, line: a[i]))
                i += 1
            } else {
                ops.append(DiffOp(kind: .insert, line: b[j]))
                j += 1
            }
        }
        while i < n {
            ops.append(DiffOp(kind: .delete, line: a[i]))
            i += 1
        }
        while j < m {
            ops.append(DiffOp(kind: .insert, line: b[j]))
            j += 1
        }
        return ops
    }

    private static func truncateLine(_ line: String, maxRunes: Int) -> String {
        let scalars = Array(line.unicodeScalars)
        guard scalars.count > maxRunes, maxRunes > 1 else { return line }
        return String(String.UnicodeScalarView(scalars.prefix(maxRunes - 1))) + "..."
    }

    private static func buildBoundedDiffPreview(_ lines: [String], lineCountTruncated: Bool) -> String {
        let truncNotice = "\n...(diff preview truncated)"
        var out = ""
        var byteTruncated = false

        for (idx, rawLine) in lines.enumerated() {
            let line = truncateLine(rawLine, maxRunes: maxDiffPreviewLineRunes)
            let sepLen = idx > 0 ? 1 : 0
            let reserve = (idx < lines.count - 1 || lineCountTruncated) ? truncNotice.utf8.count : 0
            if out.utf8.count + sepLen + line.utf8.count + reserve > maxDiffPreviewBytes {
                if out.isEmpty {
                    let avail = max(0, maxDiffPreviewBytes - truncNotice.utf8.count)
                    out = truncateUTF8Bytes(line, maxBytes: avail)
                }
                byteTruncated = true
                break
            }
            if idx > 0 { out.append("\n") }
            out.append(line)
        }

        if (byteTruncated || lineCountTruncated) && out.utf8.count + truncNotice.utf8.count <= maxDiffPreviewBytes {
            out.append(truncNotice)
        }
        return out
    }

    public static func truncateUTF8Bytes(_ s: String, maxBytes: Int) -> String {
        guard maxBytes > 0, s.utf8.count > maxBytes else {
            return maxBytes <= 0 ? "" : s
        }
        var out = ""
        out.reserveCapacity(maxBytes)
        var used = 0
        for scalar in s.unicodeScalars {
            let len = scalar.utf8.count
            if used + len > maxBytes { break }
            out.unicodeScalars.append(scalar)
            used += len
        }
        return out
    }

    // MARK: - 3-Level Unique File Edit Matching (1:1 Byte-Offset Port of desktop/clienttools/file_lock.go)

    public struct EditCandidateLine: Sendable, Equatable {
        public let lineNo: Int
        public let snippet: String
        public let score: Double
    }

    public enum FileEditMatchResult: Sendable, Equatable {
        case matched(String)
        case notFound(detail: String)
        case ambiguous(count: Int, lineNumbers: [Int], detail: String)
    }

    private struct FileEditSpan {
        let startByte: Int
        let endByte: Int
        let lineNo: Int
    }

    private struct RawLineSpan {
        let text: String
        let startByte: Int
        let endText: Int
        let endWithEOL: Int
    }

    /// Detects the dominant line ending of a file (`"\r\n"` when CRLF is present, else `"\n"`).
    public static func detectFileEOL(_ content: String) -> String {
        content.contains("\r\n") ? "\r\n" : "\n"
    }

    /// Normalizes line endings in `text` to `eol` without ever producing `"\r\r\n"`.
    public static func applyFileEOL(_ text: String, eol: String) -> String {
        let norm = text
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
        if eol == "\r\n" {
            return norm.replacingOccurrences(of: "\n", with: "\r\n")
        }
        return norm
    }

    /// 3-level strictly unique replacement matching using original UTF-8 byte offsets:
    /// 1. Exact byte-span match
    /// 2. LF/CRLF normalized match mapped back to exact original byte offsets
    /// 3. Line-by-line trailing space/tab trimmed match with explicit trailing `\n` handling
    ///
    /// Only the matched `[startByte, endByte]` slice is replaced; untouched lines in mixed-EOL
    /// files remain 100% byte-for-byte identical.
    public static func matchAndReplaceFileEdit(
        content: String,
        oldText: String,
        newText: String
    ) -> FileEditMatchResult {
        let contentBytes = Array(content.utf8)
        let oldBytes = Array(oldText.utf8)
        let fileEOL = detectFileEOL(content)

        func buildReplacement(span: FileEditSpan, exactLevel: Bool) -> String {
            var repl = newText
            if !exactLevel || fileEOL == "\r\n" {
                repl = applyFileEOL(newText, eol: fileEOL)
            }
            let replBytes = Array(repl.utf8)
            var out: [UInt8] = []
            out.reserveCapacity(contentBytes.count - (span.endByte - span.startByte) + replBytes.count)
            out.append(contentsOf: contentBytes[0..<span.startByte])
            out.append(contentsOf: replBytes)
            out.append(contentsOf: contentBytes[span.endByte..<contentBytes.count])
            return String(decoding: out, as: UTF8.self)
        }

        // Level 1: exact byte match
        let exactSpans = findExactSpans(contentBytes: contentBytes, needleBytes: oldBytes)
        if !exactSpans.isEmpty {
            if exactSpans.count > 1 {
                let nums = exactSpans.map(\.lineNo)
                let joined = nums.map(String.init).joined(separator: ", ")
                return .ambiguous(
                    count: exactSpans.count,
                    lineNumbers: nums,
                    detail: "old_text matched \(exactSpans.count) locations (lines \(joined)); provide more surrounding context."
                )
            }
            return .matched(buildReplacement(span: exactSpans[0], exactLevel: true))
        }

        // Level 2: LF/CRLF normalized match mapped back to original byte offsets
        let eolSpans = findEOLNormalizedSpans(contentBytes: contentBytes, needle: oldText)
        if !eolSpans.isEmpty {
            if eolSpans.count > 1 {
                let nums = eolSpans.map(\.lineNo)
                let joined = nums.map(String.init).joined(separator: ", ")
                return .ambiguous(
                    count: eolSpans.count,
                    lineNumbers: nums,
                    detail: "old_text (ignoring line-ending differences) matched \(eolSpans.count) locations (lines \(joined)); provide more surrounding context."
                )
            }
            return .matched(buildReplacement(span: eolSpans[0], exactLevel: false))
        }

        // Level 3: line-by-line trailing horizontal whitespace trimmed match
        let trimmedSpans = findTrimmedTrailingSpaceSpans(contentBytes: contentBytes, needle: oldText)
        if !trimmedSpans.isEmpty {
            if trimmedSpans.count > 1 {
                let nums = trimmedSpans.map(\.lineNo)
                let joined = nums.map(String.init).joined(separator: ", ")
                return .ambiguous(
                    count: trimmedSpans.count,
                    lineNumbers: nums,
                    detail: "old_text (ignoring trailing whitespace) matched \(trimmedSpans.count) locations (lines \(joined)); provide more surrounding context."
                )
            }
            return .matched(buildReplacement(span: trimmedSpans[0], exactLevel: false))
        }

        // Zero matches: provide 1-3 closest candidate lines for fast self-correction.
        let candidates = findClosestEditCandidates(contentBytes: contentBytes, needle: oldText, maxCandidates: 3)
        if candidates.isEmpty {
            return .notFound(detail: "Could not find old_text in target file; re-read the file and provide exact context.")
        }
        var lines = ["Could not find old_text in target file. Closest candidate lines:"]
        for c in candidates {
            lines.append("- L\(c.lineNo): \(c.snippet)")
        }
        lines.append("Check the lines above and retry with exact context.")
        return .notFound(detail: lines.joined(separator: "\n"))
    }

    private static func lineNumberAtByte(_ contentBytes: [UInt8], byteOffset: Int) -> Int {
        guard byteOffset > 0 else { return 1 }
        let clamped = min(byteOffset, contentBytes.count)
        var lineNo = 1
        for i in 0..<clamped where contentBytes[i] == 0x0A {
            lineNo += 1
        }
        return lineNo
    }

    private static func indexOfSubslice(_ haystack: [UInt8], needle: [UInt8], from start: Int) -> Int? {
        let hCount = haystack.count
        let nCount = needle.count
        guard nCount > 0, start >= 0, start + nCount <= hCount else { return nil }
        let first = needle[0]
        let limit = hCount - nCount
        var i = start
        while i <= limit {
            if haystack[i] == first {
                var matched = true
                var j = 1
                while j < nCount {
                    if haystack[i + j] != needle[j] {
                        matched = false
                        break
                    }
                    j += 1
                }
                if matched {
                    return i
                }
            }
            i += 1
        }
        return nil
    }

    private static func findExactSpans(contentBytes: [UInt8], needleBytes: [UInt8]) -> [FileEditSpan] {
        guard !needleBytes.isEmpty else { return [] }
        var spans: [FileEditSpan] = []
        var offset = 0
        while let idx = indexOfSubslice(contentBytes, needle: needleBytes, from: offset) {
            let end = idx + needleBytes.count
            spans.append(FileEditSpan(
                startByte: idx,
                endByte: end,
                lineNo: lineNumberAtByte(contentBytes, byteOffset: idx)
            ))
            offset = end
        }
        return spans
    }

    private static func buildNormalizedWithByteMap(_ contentBytes: [UInt8]) -> (norm: [UInt8], origMap: [Int]) {
        var norm: [UInt8] = []
        norm.reserveCapacity(contentBytes.count)
        var origMap: [Int] = []
        origMap.reserveCapacity(contentBytes.count + 1)

        var i = 0
        while i < contentBytes.count {
            if contentBytes[i] == 0x0D {
                origMap.append(i)
                norm.append(0x0A)
                if i + 1 < contentBytes.count && contentBytes[i + 1] == 0x0A {
                    i += 2
                } else {
                    i += 1
                }
                continue
            }
            origMap.append(i)
            norm.append(contentBytes[i])
            i += 1
        }
        origMap.append(contentBytes.count)
        return (norm, origMap)
    }

    private static func findEOLNormalizedSpans(contentBytes: [UInt8], needle: String) -> [FileEditSpan] {
        let normNeedleStr = applyFileEOL(needle, eol: "\n")
        let normNeedleBytes = Array(normNeedleStr.utf8)
        guard !normNeedleBytes.isEmpty else { return [] }

        let (normContent, origMap) = buildNormalizedWithByteMap(contentBytes)
        var spans: [FileEditSpan] = []
        var offset = 0
        while let nStart = indexOfSubslice(normContent, needle: normNeedleBytes, from: offset) {
            let nEnd = nStart + normNeedleBytes.count
            let origStart = origMap[nStart]
            let origEnd = origMap[nEnd]
            spans.append(FileEditSpan(
                startByte: origStart,
                endByte: origEnd,
                lineNo: lineNumberAtByte(contentBytes, byteOffset: origStart)
            ))
            offset = nEnd
        }
        return spans
    }

    private static func splitLinesWithByteOffsets(_ contentBytes: [UInt8]) -> [RawLineSpan] {
        guard !contentBytes.isEmpty else { return [] }
        var lines: [RawLineSpan] = []
        var start = 0
        for i in 0..<contentBytes.count {
            if contentBytes[i] == 0x0A {
                var endText = i
                if endText > start && contentBytes[endText - 1] == 0x0D {
                    endText -= 1
                }
                let text = String(decoding: contentBytes[start..<endText], as: UTF8.self)
                lines.append(RawLineSpan(text: text, startByte: start, endText: endText, endWithEOL: i + 1))
                start = i + 1
            }
        }
        if start < contentBytes.count {
            var endText = contentBytes.count
            if endText > start && contentBytes[endText - 1] == 0x0D {
                endText -= 1
            }
            let text = String(decoding: contentBytes[start..<endText], as: UTF8.self)
            lines.append(RawLineSpan(text: text, startByte: start, endText: endText, endWithEOL: contentBytes.count))
        }
        return lines
    }

    private static func findTrimmedTrailingSpaceSpans(contentBytes: [UInt8], needle: String) -> [FileEditSpan] {
        let normNeedle = applyFileEOL(needle, eol: "\n")
        let hasTrailingLF = normNeedle.hasSuffix("\n")
        let needleBody = hasTrailingLF ? String(normNeedle.dropLast()) : normNeedle
        let needleLines = needleBody.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        guard !needleLines.isEmpty else { return [] }
        let trimmedNeedle = needleLines.map(trimTrailingHorizontalWhitespace)

        let rawLines = splitLinesWithByteOffsets(contentBytes)
        guard rawLines.count >= trimmedNeedle.count else { return [] }

        var spans: [FileEditSpan] = []
        var i = 0
        let maxStart = rawLines.count - trimmedNeedle.count
        while i <= maxStart {
            var matched = true
            for j in 0..<trimmedNeedle.count {
                if trimTrailingHorizontalWhitespace(rawLines[i + j].text) != trimmedNeedle[j] {
                    matched = false
                    break
                }
            }
            if !matched {
                i += 1
                continue
            }
            let startByte = rawLines[i].startByte
            let lastLine = rawLines[i + trimmedNeedle.count - 1]
            let endByte = hasTrailingLF ? lastLine.endWithEOL : lastLine.endText
            spans.append(FileEditSpan(startByte: startByte, endByte: endByte, lineNo: i + 1))
            i += trimmedNeedle.count
        }
        return spans
    }

    private static func findClosestEditCandidates(
        contentBytes: [UInt8],
        needle: String,
        maxCandidates: Int
    ) -> [EditCandidateLine] {
        let cap = max(1, maxCandidates)
        let normNeedle = applyFileEOL(needle, eol: "\n")
        var anchor = ""
        for line in normNeedle.split(separator: "\n", omittingEmptySubsequences: false) {
            let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                anchor = trimmed
                break
            }
        }
        guard !anchor.isEmpty else { return [] }

        let anchorLower = anchor.lowercased()
        let anchorTokens = tokenizeEditLine(anchorLower)
        let rawLines = splitLinesWithByteOffsets(contentBytes)

        var cands: [EditCandidateLine] = []
        for (idx, rl) in rawLines.enumerated() {
            let trimmed = rl.text.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { continue }
            let score = scoreLineSimilarity(
                anchorLower: anchorLower,
                anchorTokens: anchorTokens,
                candLower: trimmed.lowercased()
            )
            guard score > 0.15 else { continue }
            let scalars = Array(rl.text.unicodeScalars)
            let snippet = scalars.count > 120
                ? String(String.UnicodeScalarView(scalars.prefix(120))) + "..."
                : rl.text
            cands.append(EditCandidateLine(lineNo: idx + 1, snippet: snippet, score: score))
        }

        cands.sort { lhs, rhs in
            if lhs.score != rhs.score {
                return lhs.score > rhs.score
            }
            return lhs.lineNo < rhs.lineNo
        }
        return Array(cands.prefix(cap))
    }

    private static func tokenizeEditLine(_ s: String) -> [String] {
        var tokens: [String] = []
        var current = String.UnicodeScalarView()
        for scalar in s.unicodeScalars {
            let v = scalar.value
            let isWord = (v >= 0x61 && v <= 0x7A)
                || (v >= 0x30 && v <= 0x39)
                || v == 0x5F
                || v >= 0x4E00
            if isWord {
                current.append(scalar)
            } else if !current.isEmpty {
                tokens.append(String(current))
                current.removeAll(keepingCapacity: true)
            }
        }
        if !current.isEmpty {
            tokens.append(String(current))
        }
        return tokens
    }

    private static func scoreLineSimilarity(
        anchorLower: String,
        anchorTokens: [String],
        candLower: String
    ) -> Double {
        if candLower == anchorLower { return 1.0 }
        if candLower.contains(anchorLower) || anchorLower.contains(candLower) {
            let minLen = min(anchorLower.count, candLower.count)
            let maxLen = max(anchorLower.count, candLower.count)
            if maxLen > 0 {
                return 0.65 + 0.30 * (Double(minLen) / Double(maxLen))
            }
        }
        guard !anchorTokens.isEmpty else { return 0 }
        let candTokens = tokenizeEditLine(candLower)
        guard !candTokens.isEmpty else { return 0 }
        let candSet = Set(candTokens)
        var hits = 0
        for tk in anchorTokens where candSet.contains(tk) {
            hits += 1
        }
        guard hits > 0 else { return 0 }
        let denom = max(anchorTokens.count, candTokens.count)
        return 0.6 * Double(hits) / Double(denom)
    }

    private static func trimTrailingHorizontalWhitespace(_ line: String) -> String {
        var end = line.endIndex
        while end > line.startIndex {
            let prev = line.index(before: end)
            let ch = line[prev]
            if ch == " " || ch == "\t" {
                end = prev
            } else {
                break
            }
        }
        return String(line[..<end])
    }

    // MARK: - Doublestar Glob Matching

    public static func matchGlobPattern(pattern: String, relSlash: String, displayPath: String) -> Bool {
        let pat = pattern.replacingOccurrences(of: "\\", with: "/").trimmingCharacters(in: .whitespacesAndNewlines)
        if pat.isEmpty || pat == "*" || pat == "**" || pat == "**/*" {
            return true
        }
        if !pat.contains("/") {
            let base = (relSlash as NSString).lastPathComponent
            if matchGlobSegment(pat, base) {
                return true
            }
        }
        return matchDoublestar(pat, relSlash) || matchDoublestar(pat, displayPath)
    }

    private static func matchDoublestar(_ pattern: String, _ target: String) -> Bool {
        let rawPat = pattern.trimmingCharacters(in: CharacterSet(charactersIn: "/")).split(separator: "/").map(String.init)
        var patSegs: [String] = []
        for seg in rawPat {
            if seg == "**" && patSegs.last == "**" { continue }
            patSegs.append(seg)
        }
        let tgtSegs = target.trimmingCharacters(in: CharacterSet(charactersIn: "/")).split(separator: "/").map(String.init)

        var prev = [Bool](repeating: false, count: tgtSegs.count + 1)
        var curr = [Bool](repeating: false, count: tgtSegs.count + 1)
        prev[0] = true

        for i in 1...max(1, patSegs.count) {
            if i > patSegs.count { break }
            for j in 0...tgtSegs.count { curr[j] = false }
            let p = patSegs[i - 1]
            if p == "**" {
                var matched = false
                for j in 0...tgtSegs.count {
                    if prev[j] { matched = true }
                    curr[j] = matched
                }
            } else {
                for j in 1...tgtSegs.count {
                    if prev[j - 1] && matchGlobSegment(p, tgtSegs[j - 1]) {
                        curr[j] = true
                    }
                }
            }
            swap(&prev, &curr)
        }
        return prev[tgtSegs.count]
    }

    /// Matches a single path segment against a glob pattern supporting `*`, `?`, and `[...]` character classes
    /// (including ranges like `[a-z]`, negation `[!0-9]` / `[^0-9]`, and backslash escaping).
    private static func matchGlobSegment(_ pattern: String, _ text: String) -> Bool {
        let p = Array(pattern)
        let t = Array(text)
        var pi = 0
        var ti = 0
        var starIdx: Int?
        var matchIdx = 0

        while ti < t.count {
            if pi < p.count && p[pi] == "*" {
                starIdx = pi
                matchIdx = ti
                pi += 1
            } else if pi < p.count && p[pi] == "[" {
                if let (matched, nextPi) = matchCharClass(p, startIndex: pi, target: t[ti]) {
                    if matched {
                        pi = nextPi
                        ti += 1
                        continue
                    }
                } else if p[pi] == t[ti] {
                    // Unclosed '[' falls back to literal character match.
                    pi += 1
                    ti += 1
                    continue
                }
                if let star = starIdx {
                    pi = star + 1
                    matchIdx += 1
                    ti = matchIdx
                } else {
                    return false
                }
            } else if pi < p.count && p[pi] == "\\" && pi + 1 < p.count {
                if p[pi + 1] == t[ti] {
                    pi += 2
                    ti += 1
                } else if let star = starIdx {
                    pi = star + 1
                    matchIdx += 1
                    ti = matchIdx
                } else {
                    return false
                }
            } else if pi < p.count && (p[pi] == "?" || p[pi] == t[ti]) {
                pi += 1
                ti += 1
            } else if let star = starIdx {
                pi = star + 1
                matchIdx += 1
                ti = matchIdx
            } else {
                return false
            }
        }
        while pi < p.count && p[pi] == "*" {
            pi += 1
        }
        return pi == p.count
    }

    private static func matchCharClass(
        _ p: [Character],
        startIndex: Int,
        target: Character
    ) -> (matched: Bool, nextIndex: Int)? {
        var idx = startIndex + 1
        guard idx < p.count else { return nil }

        var negated = false
        if p[idx] == "!" || p[idx] == "^" {
            negated = true
            idx += 1
        }

        let contentStart = idx
        var matched = false
        let targetScalars = Array(target.unicodeScalars)
        let targetVal = targetScalars.first?.value

        while idx < p.count {
            if p[idx] == "]" && idx > contentStart {
                return (negated ? !matched : matched, idx + 1)
            }

            let loChar: Character
            if p[idx] == "\\" && idx + 1 < p.count {
                idx += 1
                loChar = p[idx]
            } else {
                loChar = p[idx]
            }
            idx += 1

            if idx + 1 < p.count && p[idx] == "-" && p[idx + 1] != "]" {
                idx += 1 // skip '-'
                let hiChar: Character
                if p[idx] == "\\" && idx + 1 < p.count {
                    idx += 1
                    hiChar = p[idx]
                } else {
                    hiChar = p[idx]
                }
                idx += 1

                if let tv = targetVal,
                   let loV = loChar.unicodeScalars.first?.value,
                   let hiV = hiChar.unicodeScalars.first?.value,
                   loV <= hiV,
                   tv >= loV && tv <= hiV
                {
                    matched = true
                }
            } else if loChar == target {
                matched = true
            }
        }
        // Unclosed bracket expression.
        return nil
    }
}

// MARK: - Pure-Swift Anti-XXE & Anti-ZIP-Bomb DOCX Extractor

public enum DocxExtractionError: Error, Sendable, Equatable {
    case invalidArchive(String)
    case zipBombRejected(String)
    case missingDocumentXML
    case xmlParseFailed(String)
    case canceled
}

/// Pure-Swift DOCX extractor using ZIP Central Directory parsing + Apple `Compression`
/// (`COMPRESSION_ZLIB` raw RFC 1951 deflate) + `XMLParser` with `shouldResolveExternalEntities = false`.
public enum DocxExtractor {
    public static let maxEntries = 256
    public static let maxSingleEntryUncompressedBytes = 8 * 1024 * 1024
    public static let maxTotalUncompressedBytes = 16 * 1024 * 1024
    public static let maxCompressionRatio = 100
    public static let ratioCheckMinUncompressedBytes = 4 * 1024 * 1024
    public static let maxExtractedUTF8Bytes = 128 * 1024

    private struct ZipEntry {
        let name: String
        let compressionMethod: UInt16
        let compressedSize: Int
        let uncompressedSize: Int
        let localHeaderOffset: Int
    }

    public static func extractText(from data: Data) throws -> (text: String, truncated: Bool) {
        let bytes = [UInt8](data)
        let entries = try parseCentralDirectory(bytes)
        guard entries.count <= maxEntries else {
            throw DocxExtractionError.zipBombRejected("DOCX archive entry count exceeds safety limit (\(maxEntries)).")
        }

        var hasDocumentXML = false
        var seenTargetNames: Set<String> = []
        var targets: [ZipEntry] = []

        for entry in entries {
            if Task.isCancelled { throw DocxExtractionError.canceled }
            let name = entry.name
            if name.hasPrefix("/") || name.hasPrefix("\\") || name.contains("..") || name.contains("\\") {
                throw DocxExtractionError.zipBombRejected("DOCX contains illegal internal entry path.")
            }
            if entry.uncompressedSize > maxSingleEntryUncompressedBytes {
                throw DocxExtractionError.zipBombRejected("DOCX entry uncompressed size exceeds 8 MiB limit.")
            }
            if entry.compressedSize > 0,
               entry.uncompressedSize > ratioCheckMinUncompressedBytes,
               entry.uncompressedSize / entry.compressedSize > maxCompressionRatio
            {
                throw DocxExtractionError.zipBombRejected("DOCX compression ratio exceeds safety limit (100x).")
            }

            let lower = name.lowercased()
            if lower == "word/document.xml" {
                guard seenTargetNames.insert(lower).inserted else {
                    throw DocxExtractionError.invalidArchive("DOCX contains duplicate word/document.xml entries.")
                }
                hasDocumentXML = true
                targets.append(entry)
            } else if (lower.hasPrefix("word/header") || lower.hasPrefix("word/footer")) && lower.hasSuffix(".xml") {
                guard seenTargetNames.insert(lower).inserted else {
                    throw DocxExtractionError.invalidArchive("DOCX contains duplicate XML part \(lower).")
                }
                targets.append(entry)
            }
        }

        guard hasDocumentXML else {
            throw DocxExtractionError.missingDocumentXML
        }

        targets.sort { entrySortKey($0.name) < entrySortKey($1.name) }

        var totalUncompressed = 0
        var assembled = ""
        var truncated = false

        for entry in targets {
            if Task.isCancelled { throw DocxExtractionError.canceled }
            let rawXML = try decompressEntry(entry, from: bytes, totalUncompressed: &totalUncompressed)
            let remainingBudget = max(0, maxExtractedUTF8Bytes - assembled.utf8.count)
            if remainingBudget == 0 {
                truncated = true
                break
            }
            let (extracted, xmlTruncated) = try parseWordXML(rawXML, maxOutputBytes: remainingBudget + 4096)
            if xmlTruncated {
                truncated = true
            }
            guard !extracted.isEmpty else { continue }

            if !assembled.isEmpty {
                assembled.append("\n\n")
            }
            let remaining = maxExtractedUTF8Bytes - assembled.utf8.count
            if remaining <= 0 {
                truncated = true
                break
            }
            if extracted.utf8.count > remaining {
                assembled.append(FileTextUtilities.truncateUTF8Bytes(extracted, maxBytes: remaining))
                truncated = true
                break
            }
            assembled.append(extracted)
            if xmlTruncated {
                break
            }
        }

        return (assembled.trimmingCharacters(in: .whitespacesAndNewlines), truncated)
    }

    private static func entrySortKey(_ name: String) -> String {
        let lower = name.lowercased()
        if lower.hasPrefix("word/header") { return "0_\(lower)" }
        if lower == "word/document.xml" { return "1_\(lower)" }
        return "2_\(lower)"
    }

    private static func parseCentralDirectory(_ bytes: [UInt8]) throws -> [ZipEntry] {
        let count = bytes.count
        guard count >= 22 else {
            throw DocxExtractionError.invalidArchive("Archive is too small to be a valid ZIP/DOCX.")
        }

        // Locate End of Central Directory (EOCD) signature 0x06054b50 from the end,
        // validating exact trailing comment bounds (`pos + 22 + commentLen == count`).
        let minOffset = max(0, count - 65_557)
        var eocdOffset: Int?
        var pos = count - 22
        while pos >= minOffset {
            if bytes[pos] == 0x50 && bytes[pos + 1] == 0x4B && bytes[pos + 2] == 0x05 && bytes[pos + 3] == 0x06 {
                let commentLen = Int(readUInt16LE(bytes, pos + 20))
                if pos + 22 + commentLen == count {
                    eocdOffset = pos
                    break
                }
            }
            pos -= 1
        }
        guard let eocd = eocdOffset else {
            throw DocxExtractionError.invalidArchive("Missing valid ZIP End of Central Directory record.")
        }

        let totalEntries = Int(readUInt16LE(bytes, eocd + 10))
        let cdSize = Int(readUInt32LE(bytes, eocd + 12))
        let cdOffset = Int(readUInt32LE(bytes, eocd + 16))
        guard totalEntries <= maxEntries else {
            throw DocxExtractionError.zipBombRejected("DOCX central directory declares more than \(maxEntries) entries.")
        }
        guard cdOffset >= 0, cdSize >= 0, cdOffset + cdSize <= eocd else {
            throw DocxExtractionError.invalidArchive("Invalid ZIP Central Directory bounds.")
        }

        var entries: [ZipEntry] = []
        entries.reserveCapacity(totalEntries)
        var cursor = cdOffset
        let cdEnd = cdOffset + cdSize

        while cursor + 46 <= cdEnd && entries.count < totalEntries {
            guard bytes[cursor] == 0x50,
                  bytes[cursor + 1] == 0x4B,
                  bytes[cursor + 2] == 0x01,
                  bytes[cursor + 3] == 0x02
            else {
                throw DocxExtractionError.invalidArchive("Invalid ZIP Central Directory file header signature.")
            }

            let method = readUInt16LE(bytes, cursor + 10)
            let compSize = Int(readUInt32LE(bytes, cursor + 20))
            let uncompSize = Int(readUInt32LE(bytes, cursor + 24))
            let nameLen = Int(readUInt16LE(bytes, cursor + 28))
            let extraLen = Int(readUInt16LE(bytes, cursor + 30))
            let commentLen = Int(readUInt16LE(bytes, cursor + 32))
            let localOffset = Int(readUInt32LE(bytes, cursor + 42))

            let nameStart = cursor + 46
            let nameEnd = nameStart + nameLen
            guard nameEnd <= cdEnd else {
                throw DocxExtractionError.invalidArchive("Truncated ZIP entry filename.")
            }
            let name = String(decoding: bytes[nameStart..<nameEnd], as: UTF8.self)
            entries.append(ZipEntry(
                name: name,
                compressionMethod: method,
                compressedSize: compSize,
                uncompressedSize: uncompSize,
                localHeaderOffset: localOffset
            ))

            cursor = nameEnd + extraLen + commentLen
        }

        guard entries.count == totalEntries else {
            throw DocxExtractionError.invalidArchive("ZIP Central Directory entry count mismatch.")
        }
        return entries
    }

    private static func decompressEntry(
        _ entry: ZipEntry,
        from bytes: [UInt8],
        totalUncompressed: inout Int
    ) throws -> Data {
        let lh = entry.localHeaderOffset
        guard lh >= 0, lh + 30 <= bytes.count else {
            throw DocxExtractionError.invalidArchive("Invalid ZIP local header offset.")
        }
        guard bytes[lh] == 0x50, bytes[lh + 1] == 0x4B, bytes[lh + 2] == 0x03, bytes[lh + 3] == 0x04 else {
            throw DocxExtractionError.invalidArchive("Invalid ZIP local file header signature.")
        }
        let localMethod = readUInt16LE(bytes, lh + 8)
        guard localMethod == entry.compressionMethod else {
            throw DocxExtractionError.invalidArchive("ZIP local file header compression method mismatch.")
        }
        let localNameLen = Int(readUInt16LE(bytes, lh + 26))
        let localExtraLen = Int(readUInt16LE(bytes, lh + 28))
        let dataStart = lh + 30 + localNameLen + localExtraLen
        let dataEnd = dataStart + entry.compressedSize
        guard dataStart >= lh + 30, dataEnd <= bytes.count else {
            throw DocxExtractionError.invalidArchive("Truncated ZIP entry payload.")
        }

        let remainingGlobal = maxTotalUncompressedBytes - totalUncompressed
        guard remainingGlobal > 0 else {
            throw DocxExtractionError.zipBombRejected("DOCX total uncompressed size exceeds 16 MiB limit.")
        }
        let maxAllowed = min(maxSingleEntryUncompressedBytes, remainingGlobal)

        let rawPayload: Data
        switch entry.compressionMethod {
        case 0: // Stored (uncompressed)
            guard entry.compressedSize <= maxAllowed else {
                throw DocxExtractionError.zipBombRejected("DOCX stored entry exceeds uncompressed limit.")
            }
            rawPayload = Data(bytes[dataStart..<dataEnd])

        case 8: // Raw Deflate (RFC 1951 -> Apple COMPRESSION_ZLIB)
            rawPayload = try inflateRawDeflateBounded(
                bytes: bytes,
                start: dataStart,
                count: entry.compressedSize,
                maxOutputBytes: maxAllowed
            )

        default:
            throw DocxExtractionError.invalidArchive("Unsupported ZIP compression method \(entry.compressionMethod).")
        }

        if entry.compressedSize > 0,
           rawPayload.count > ratioCheckMinUncompressedBytes,
           rawPayload.count / entry.compressedSize > maxCompressionRatio
        {
            throw DocxExtractionError.zipBombRejected("DOCX actual decompression ratio exceeds safety limit (100x).")
        }

        totalUncompressed += rawPayload.count
        if totalUncompressed > maxTotalUncompressedBytes {
            throw DocxExtractionError.zipBombRejected("DOCX total uncompressed size exceeds 16 MiB limit.")
        }
        return rawPayload
    }

    private static func inflateRawDeflateBounded(
        bytes: [UInt8],
        start: Int,
        count: Int,
        maxOutputBytes: Int
    ) throws -> Data {
        if count == 0 { return Data() }

        let dummyPtr = UnsafeMutablePointer<UInt8>.allocate(capacity: 1)
        defer { dummyPtr.deallocate() }
        var stream = compression_stream(
            dst_ptr: dummyPtr,
            dst_size: 0,
            src_ptr: UnsafePointer(dummyPtr),
            src_size: 0,
            state: nil
        )
        let initStatus = compression_stream_init(&stream, COMPRESSION_STREAM_DECODE, COMPRESSION_ZLIB)
        guard initStatus == COMPRESSION_STATUS_OK else {
            throw DocxExtractionError.invalidArchive("Failed to initialize deflate decoder.")
        }
        defer { compression_stream_destroy(&stream) }

        let chunkSize = 64 * 1024
        var outChunk = [UInt8](repeating: 0, count: chunkSize)
        var result = Data()

        try bytes.withUnsafeBufferPointer { srcBuf in
            guard let base = srcBuf.baseAddress else { return }
            stream.src_ptr = base.advanced(by: start)
            stream.src_size = count

            while true {
                let status: compression_status = outChunk.withUnsafeMutableBufferPointer { dstBuf in
                    stream.dst_ptr = dstBuf.baseAddress!
                    stream.dst_size = chunkSize
                    return compression_stream_process(&stream, Int32(COMPRESSION_STREAM_FINALIZE.rawValue))
                }

                let produced = chunkSize - stream.dst_size
                if produced > 0 {
                    if result.count + produced > maxOutputBytes {
                        throw DocxExtractionError.zipBombRejected("DOCX decompressed stream exceeds safety budget.")
                    }
                    result.append(contentsOf: outChunk[0..<produced])
                }

                switch status {
                case COMPRESSION_STATUS_OK:
                    continue
                case COMPRESSION_STATUS_END:
                    return
                default:
                    throw DocxExtractionError.invalidArchive("Corrupt deflate stream inside DOCX.")
                }
            }
        }
        return result
    }

    private static func containsForbiddenXMLDeclaration(_ xmlData: Data) -> Bool {
        if scanASCIIForbiddenXMLDeclaration(xmlData) {
            return true
        }
        // Detect UTF-16LE/BE (with BOM or NUL-byte pattern) and re-scan after transcoding to UTF-8.
        if xmlData.count >= 2 {
            let b0 = xmlData[xmlData.startIndex]
            let b1 = xmlData[xmlData.index(after: xmlData.startIndex)]
            let encodings: [String.Encoding]
            if b0 == 0xFF && b1 == 0xFE {
                encodings = [.utf16LittleEndian]
            } else if b0 == 0xFE && b1 == 0xFF {
                encodings = [.utf16BigEndian]
            } else if xmlData.prefix(min(64, xmlData.count)).contains(0x00) {
                encodings = [.utf16LittleEndian, .utf16BigEndian]
            } else {
                encodings = []
            }
            for enc in encodings {
                if let decoded = String(data: xmlData, encoding: enc),
                   scanASCIIForbiddenXMLDeclaration(Data(decoded.utf8))
                {
                    return true
                }
            }
        }
        return false
    }

    private static func scanASCIIForbiddenXMLDeclaration(_ data: Data) -> Bool {
        let doctype: [UInt8] = Array("<!doctype".utf8)
        let entity: [UInt8] = Array("<!entity".utf8)
        return data.withUnsafeBytes { raw in
            guard let ptr = raw.bindMemory(to: UInt8.self).baseAddress else { return false }
            let count = raw.count
            func matchASCIIInsensitive(_ token: [UInt8], at offset: Int) -> Bool {
                guard offset + token.count <= count else { return false }
                for j in 0..<token.count {
                    var b = ptr[offset + j]
                    if b >= 0x41 && b <= 0x5A { b += 32 }
                    if b != token[j] { return false }
                }
                return true
            }
            for i in 0..<count where ptr[i] == 0x3C { // '<'
                if matchASCIIInsensitive(doctype, at: i) || matchASCIIInsensitive(entity, at: i) {
                    return true
                }
            }
            return false
        }
    }

    private static func parseWordXML(_ xmlData: Data, maxOutputBytes: Int) throws -> (text: String, truncated: Bool) {
        if containsForbiddenXMLDeclaration(xmlData) {
            throw DocxExtractionError.xmlParseFailed("XML DOCTYPE/ENTITY declarations are forbidden.")
        }
        let delegate = WordXMLParserDelegate(maxOutputBytes: maxOutputBytes)
        let parser = XMLParser(data: xmlData)
        parser.shouldResolveExternalEntities = false // Strict anti-XXE protection.
        parser.externalEntityResolvingPolicy = .never
        parser.shouldProcessNamespaces = false
        parser.delegate = delegate
        let ok = parser.parse()
        if delegate.rejectedForbiddenDeclaration {
            throw DocxExtractionError.xmlParseFailed("XML DOCTYPE/ENTITY declarations are forbidden.")
        }
        if !ok && !delegate.hitByteLimit {
            throw DocxExtractionError.xmlParseFailed(parser.parserError?.localizedDescription ?? "Malformed XML")
        }
        return (delegate.outputLines.joined(separator: "\n"), delegate.hitByteLimit)
    }

    private static func readUInt16LE(_ b: [UInt8], _ offset: Int) -> UInt16 {
        UInt16(b[offset]) | (UInt16(b[offset + 1]) << 8)
    }

    private static func readUInt32LE(_ b: [UInt8], _ offset: Int) -> UInt32 {
        UInt32(b[offset])
            | (UInt32(b[offset + 1]) << 8)
            | (UInt32(b[offset + 2]) << 16)
            | (UInt32(b[offset + 3]) << 24)
    }
}

private final class WordXMLParserDelegate: NSObject, XMLParserDelegate {
    var outputLines: [String] = []
    private(set) var hitByteLimit = false
    private(set) var rejectedForbiddenDeclaration = false
    private let maxOutputBytes: Int
    private var accumulatedUTF8Bytes = 0
    private var inTextNode = false
    private var inCell = false
    private var paraBuf = ""
    private var cellBuf = ""
    private var rowCells: [String] = []

    init(maxOutputBytes: Int) {
        self.maxOutputBytes = max(1024, maxOutputBytes)
    }

    func parser(_ parser: XMLParser, foundInternalEntityDeclarationWithName name: String, value: String?) {
        rejectedForbiddenDeclaration = true
        parser.abortParsing()
    }

    func parser(
        _ parser: XMLParser,
        foundExternalEntityDeclarationWithName name: String,
        publicID: String?,
        systemID: String?
    ) {
        rejectedForbiddenDeclaration = true
        parser.abortParsing()
    }

    func parser(
        _ parser: XMLParser,
        foundUnparsedEntityDeclarationWithName name: String,
        publicID: String?,
        systemID: String?,
        notationName: String?
    ) {
        rejectedForbiddenDeclaration = true
        parser.abortParsing()
    }

    private func localName(_ elementName: String) -> String {
        if let idx = elementName.lastIndex(of: ":") {
            return String(elementName[elementName.index(after: idx)...]).lowercased()
        }
        return elementName.lowercased()
    }

    private func appendOutputLine(_ line: String, parser: XMLParser) {
        outputLines.append(line)
        accumulatedUTF8Bytes += line.utf8.count + 1
        if accumulatedUTF8Bytes >= maxOutputBytes {
            hitByteLimit = true
            parser.abortParsing()
        }
    }

    private func flushParagraph(parser: XMLParser) {
        let trimmed = paraBuf.trimmingCharacters(in: .whitespacesAndNewlines)
        paraBuf.removeAll(keepingCapacity: true)
        guard !trimmed.isEmpty else { return }
        if inCell {
            if !cellBuf.isEmpty { cellBuf.append(" ") }
            cellBuf.append(trimmed)
        } else {
            appendOutputLine(trimmed, parser: parser)
        }
    }

    func parser(
        _ parser: XMLParser,
        didStartElement elementName: String,
        namespaceURI: String?,
        qualifiedName qName: String?,
        attributes attributeDict: [String: String] = [:]
    ) {
        switch localName(elementName) {
        case "t":
            inTextNode = true
        case "tab":
            paraBuf.append("\t")
        case "br", "cr":
            paraBuf.append("\n")
        case "tr":
            rowCells.removeAll(keepingCapacity: true)
        case "tc":
            inCell = true
            cellBuf.removeAll(keepingCapacity: true)
        default:
            break
        }
    }

    func parser(_ parser: XMLParser, foundCharacters string: String) {
        guard inTextNode else { return }
        paraBuf.append(string)
        if accumulatedUTF8Bytes + paraBuf.utf8.count + cellBuf.utf8.count >= maxOutputBytes {
            flushParagraph(parser: parser)
            if inCell {
                let trimmedCell = cellBuf.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmedCell.isEmpty {
                    rowCells.append(trimmedCell)
                    cellBuf.removeAll(keepingCapacity: true)
                }
                if !rowCells.isEmpty {
                    outputLines.append("| " + rowCells.joined(separator: " | ") + " |")
                    rowCells.removeAll(keepingCapacity: true)
                }
                inCell = false
            }
            hitByteLimit = true
            parser.abortParsing()
        }
    }

    func parser(
        _ parser: XMLParser,
        didEndElement elementName: String,
        namespaceURI: String?,
        qualifiedName qName: String?
    ) {
        switch localName(elementName) {
        case "t":
            inTextNode = false
        case "p":
            flushParagraph(parser: parser)
        case "tc":
            flushParagraph(parser: parser)
            rowCells.append(cellBuf.trimmingCharacters(in: .whitespacesAndNewlines))
            cellBuf.removeAll(keepingCapacity: true)
            inCell = false
        case "tr":
            if !rowCells.isEmpty {
                appendOutputLine("| " + rowCells.joined(separator: " | ") + " |", parser: parser)
            }
            rowCells.removeAll(keepingCapacity: true)
        default:
            break
        }
    }
}

// MARK: - Per-Path Async Lock Table & Bounded Async Concurrency Gate

internal actor PerPathAsyncLock {
    private struct Waiter {
        let id: UUID
        let continuation: CheckedContinuation<Void, Error>
    }

    private var activePaths: Set<String> = []
    private var waiters: [String: [Waiter]] = [:]

    static func normalizeKey(_ path: String) -> String {
        // Align with macOS APFS case-insensitive filesystem semantics.
        FileSecurity.posixPathClean(path).lowercased()
    }

    func withLock<T: Sendable>(forPath path: String, operation: () async throws -> T) async throws -> T {
        let key = Self.normalizeKey(path)
        try await acquire(key)
        defer { release(key) }
        return try await operation()
    }

    private func acquire(_ key: String) async throws {
        if Task.isCancelled {
            throw CancellationError()
        }
        if !activePaths.contains(key) {
            activePaths.insert(key)
            return
        }
        let waiterID = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
                if Task.isCancelled {
                    continuation.resume(throwing: CancellationError())
                    return
                }
                if !activePaths.contains(key) {
                    activePaths.insert(key)
                    continuation.resume()
                    return
                }
                waiters[key, default: []].append(Waiter(id: waiterID, continuation: continuation))
            }
        } onCancel: {
            Task {
                await self.cancelWaiter(key: key, id: waiterID)
            }
        }
    }

    private func cancelWaiter(key: String, id: UUID) {
        guard var queue = waiters[key],
              let idx = queue.firstIndex(where: { $0.id == id })
        else {
            return
        }
        let removed = queue.remove(at: idx)
        if queue.isEmpty {
            waiters.removeValue(forKey: key)
        } else {
            waiters[key] = queue
        }
        removed.continuation.resume(throwing: CancellationError())
    }

    private func release(_ key: String) {
        if var queue = waiters[key], !queue.isEmpty {
            let next = queue.removeFirst()
            if queue.isEmpty {
                waiters.removeValue(forKey: key)
            } else {
                waiters[key] = queue
            }
            next.continuation.resume()
        } else {
            activePaths.remove(key)
        }
    }
}

private actor AsyncConcurrencyGate {
    private struct Waiter {
        let id: UUID
        let continuation: CheckedContinuation<Void, Error>
    }

    private var available: Int
    private var waiters: [Waiter] = []

    init(limit: Int) {
        self.available = max(1, limit)
    }

    func withPermit<T: Sendable>(_ operation: () async throws -> T) async throws -> T {
        try await acquire()
        defer { release() }
        return try await operation()
    }

    private func acquire() async throws {
        if Task.isCancelled { throw CancellationError() }
        if available > 0 {
            available -= 1
            return
        }
        let id = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
                if Task.isCancelled {
                    continuation.resume(throwing: CancellationError())
                    return
                }
                if available > 0 {
                    available -= 1
                    continuation.resume()
                    return
                }
                waiters.append(Waiter(id: id, continuation: continuation))
            }
        } onCancel: {
            Task { await self.cancelWaiter(id: id) }
        }
    }

    private func cancelWaiter(id: UUID) {
        guard let idx = waiters.firstIndex(where: { $0.id == id }) else { return }
        let removed = waiters.remove(at: idx)
        removed.continuation.resume(throwing: CancellationError())
    }

    private func release() {
        if !waiters.isEmpty {
            let next = waiters.removeFirst()
            next.continuation.resume()
        } else {
            available += 1
        }
    }
}

// MARK: - FileTools Engine (5 of 12: file_glob, file_grep, file_read, file_write, file_edit)

/// Implements `file_glob`, `file_grep`, `file_read`, `file_write`, and `file_edit` directly on top
/// of `FileSecurity` and `ImageBudgetCompressor` with strict containment, sensitive blacklist enforcement,
/// 3-stage TOCTOU atomic writes, PDFKit/DOCX extraction, and bounded concurrency.
public final class FileTools: Sendable {
    public static let maxGlobScannedEntries = 50_000
    public static let maxGlobResults = 200
    public static let maxGrepResults = 100
    public static let maxGrepFileBytes = 5 * 1024 * 1024
    public static let maxGrepWorkers = 4
    public static let maxGrepLineChars = 16_384
    public static let grepLineBudgetNanoseconds: UInt64 = 50_000_000
    public static let grepFileBudgetNanoseconds: UInt64 = 2_000_000_000
    public static let maxTextReadBytes = 10 * 1024 * 1024
    public static let maxDocReadBytes = 20 * 1024 * 1024
    public static let maxFileWriteBytes = 2 * 1024 * 1024
    public static let textSniffBytes = 8_192
    public static let maxImageDimension = 20_000
    public static let maxImageTotalPixels: Int64 = 40_000_000
    public static let maxPDFPagesPerCall = 200
    public static let pdfExtractionTimeoutSeconds: TimeInterval = 10.0
    public static let maxConcurrentPDFJobs = 2

    private static let grepWorkerQueue = DispatchQueue(
        label: "ai.fairy.clienttools.filetools.grep",
        qos: .userInitiated,
        attributes: .concurrent
    )
    private static let blockingIOQueue = DispatchQueue(
        label: "ai.fairy.clienttools.filetools.io",
        qos: .userInitiated,
        attributes: .concurrent
    )
    private static let pdfWorkerQueue = DispatchQueue(
        label: "ai.fairy.clienttools.filetools.pdf",
        qos: .userInitiated,
        attributes: .concurrent
    )

    private let pathLocks = PerPathAsyncLock()
    private let grepGate = AsyncConcurrencyGate(limit: FileTools.maxGrepWorkers)
    private let pdfGate = AsyncConcurrencyGate(limit: FileTools.maxConcurrentPDFJobs)

    public init() {}

    /// Inspects image header metadata via ImageIO without decoding full pixel buffers.
    /// Rejects malformed headers, non-positive sizes, dimensions > 20,000 px, or total pixels > 40,000,000.
    public static func isSafeImageDimensions(data: Data) -> Bool {
        guard !data.isEmpty,
              let source = CGImageSourceCreateWithData(data as CFData, nil),
              let props = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any],
              let widthNum = props[kCGImagePropertyPixelWidth] as? NSNumber,
              let heightNum = props[kCGImagePropertyPixelHeight] as? NSNumber
        else {
            return false
        }
        let width = widthNum.intValue
        let height = heightNum.intValue
        guard width > 0, height > 0 else { return false }
        guard width <= maxImageDimension, height <= maxImageDimension else { return false }
        let totalPixels = Int64(width) * Int64(height)
        return totalPixels > 0 && totalPixels <= maxImageTotalPixels
    }

    // MARK: - 5. file_glob

    public func executeFileGlob(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "File search was canceled.")
        }
        guard policy.allowFileRead else {
            return .failure(for: request, code: "disabled", message: "Local file read is disabled in Settings.")
        }
        let dirs = policy.resolvedAuthorizedDirs
        guard !dirs.isEmpty else {
            return .failure(for: request, code: "no_authorized_dirs", message: FileSecurityError.noAuthorizedDirs.userMessage)
        }

        struct GlobArgs: Decodable {
            let pattern: String?
            let path: String?
            let limit: Int?
        }

        let args: GlobArgs
        do {
            args = try request.decodeArguments(GlobArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_arguments", message: "Invalid file_glob arguments.")
        }

        let pattern = (args.pattern ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let effectivePattern = pattern.isEmpty ? "**/*" : pattern
        let rawLimit = args.limit ?? Self.maxGlobResults
        let limit = (rawLimit <= 0 || rawLimit > Self.maxGlobResults) ? Self.maxGlobResults : rawLimit

        let walkRoots: [(realPath: String, prefix: String)]
        do {
            walkRoots = try resolveWalkRoots(dirs: dirs, rawSubPath: args.path)
        } catch let secError as FileSecurityError {
            return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
        } catch {
            return .failure(for: request, code: "io_error", message: "Failed to resolve search roots.")
        }

        struct GlobHit {
            let displayPath: String
            let size: Int64
            let modTime: Date
        }

        let realRoots = FileSecurity.resolveRealAuthorizedRoots(dirs)
        var hits: [GlobHit] = []
        var scanned = 0
        var cappedScan = false

        for root in walkRoots {
            if Task.isCancelled {
                return .failure(for: request, code: "canceled", message: "File search was canceled.")
            }

            var st = stat()
            guard Darwin.fstatat(AT_FDCWD, root.realPath, &st, 0) == 0 else { continue }
            if (st.st_mode & S_IFMT) != S_IFDIR {
                if !FileSecurity.checkSensitivePath(root.realPath).blocked {
                    let base = (root.realPath as NSString).lastPathComponent
                    if FileTextUtilities.matchGlobPattern(pattern: effectivePattern, relSlash: base, displayPath: root.prefix) {
                        hits.append(GlobHit(
                            displayPath: root.prefix,
                            size: Int64(st.st_size),
                            modTime: Date(timeIntervalSince1970: TimeInterval(st.st_mtimespec.tv_sec))
                        ))
                    }
                }
                continue
            }

            var stack: [String] = [root.realPath]
            while let currentDir = stack.popLast() {
                if Task.isCancelled {
                    return .failure(for: request, code: "canceled", message: "File search was canceled.")
                }
                guard let children = try? FileManager.default.contentsOfDirectory(atPath: currentDir) else {
                    continue
                }
                for name in children {
                    if Task.isCancelled {
                        return .failure(for: request, code: "canceled", message: "File search was canceled.")
                    }
                    scanned += 1
                    if scanned > Self.maxGlobScannedEntries {
                        cappedScan = true
                        stack.removeAll()
                        break
                    }
                    if FileSecurity.shouldIgnoreWalkEntry(name) {
                        continue
                    }

                    let childPath = (currentDir as NSString).appendingPathComponent(name)
                    if FileSecurity.checkSensitivePath(childPath).blocked {
                        continue
                    }

                    var lst = stat()
                    guard Darwin.lstat(childPath, &lst) == 0 else { continue }
                    let fileType = lst.st_mode & S_IFMT

                    if fileType == S_IFLNK {
                        // Validate symlink target stays inside authorized roots & is non-sensitive; never recurse symlink dirs.
                        guard let resolvedTarget = resolveRealpath(childPath),
                              (try? FileSecurity.validateAuthorizedPath(realRoots: realRoots, realTarget: resolvedTarget)) != nil
                        else {
                            continue
                        }
                        var targetStat = stat()
                        guard Darwin.fstatat(AT_FDCWD, resolvedTarget, &targetStat, 0) == 0,
                              (targetStat.st_mode & S_IFMT) == S_IFREG
                        else {
                            continue
                        }
                        let relSlash = relativeSlashPath(fromRoot: root.realPath, target: childPath)
                        let display = "\(root.prefix)/\(relSlash)"
                        if FileTextUtilities.matchGlobPattern(pattern: effectivePattern, relSlash: relSlash, displayPath: display) {
                            hits.append(GlobHit(
                                displayPath: display,
                                size: Int64(targetStat.st_size),
                                modTime: Date(timeIntervalSince1970: TimeInterval(targetStat.st_mtimespec.tv_sec))
                            ))
                        }
                        continue
                    }

                    if fileType == S_IFDIR {
                        stack.append(childPath)
                        continue
                    }

                    if fileType == S_IFREG {
                        let relSlash = relativeSlashPath(fromRoot: root.realPath, target: childPath)
                        let display = "\(root.prefix)/\(relSlash)"
                        if FileTextUtilities.matchGlobPattern(pattern: effectivePattern, relSlash: relSlash, displayPath: display) {
                            hits.append(GlobHit(
                                displayPath: display,
                                size: Int64(lst.st_size),
                                modTime: Date(timeIntervalSince1970: TimeInterval(lst.st_mtimespec.tv_sec))
                            ))
                        }
                    }
                }
            }
        }

        hits.sort { lhs, rhs in
            if lhs.modTime != rhs.modTime {
                return lhs.modTime > rhs.modTime
            }
            return lhs.displayPath < rhs.displayPath
        }

        let totalMatched = hits.count
        let limitTruncated = totalMatched > limit
        if limitTruncated {
            hits = Array(hits.prefix(limit))
        }

        if hits.isEmpty {
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "file_glob",
                ok: true,
                summary: "No matching files found",
                content: "(no matching files)"
            )
        }

        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "yyyy-MM-dd HH:mm"

        var lines: [String] = []
        lines.reserveCapacity(hits.count + 2)
        for h in hits {
            lines.append("\(h.displayPath) (\(h.size) B, \(formatter.string(from: h.modTime)))")
        }
        if limitTruncated {
            lines.append("...matched \(totalMatched) files total; showing top \(hits.count) by modification time.")
        }
        if cappedScan {
            lines.append("(scan limit reached; results truncated)")
        }

        let (content, textTruncated) = FileTextUtilities.truncateUTF83070(
            lines.joined(separator: "\n"),
            maxRunes: FileTextUtilities.maxLocalOutputRunes
        )
        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "file_glob",
            ok: true,
            summary: "Found \(hits.count) local files",
            content: content,
            outputTruncated: limitTruncated || cappedScan || textTruncated
        )
    }

    // MARK: - 6. file_grep

    public func executeFileGrep(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Content search was canceled.")
        }
        guard policy.allowFileRead else {
            return .failure(for: request, code: "disabled", message: "Local file read is disabled in Settings.")
        }
        let dirs = policy.resolvedAuthorizedDirs
        guard !dirs.isEmpty else {
            return .failure(for: request, code: "no_authorized_dirs", message: FileSecurityError.noAuthorizedDirs.userMessage)
        }

        struct GrepArgs: Decodable {
            let query: String?
            let path: String?
            let glob: String?
            let isRegex: Bool?
            let caseSensitive: Bool?
            let limit: Int?

            enum CodingKeys: String, CodingKey {
                case query
                case path
                case glob
                case isRegex = "is_regex"
                case caseSensitive = "case_sensitive"
                case limit
            }
        }

        let args: GrepArgs
        do {
            args = try request.decodeArguments(GrepArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_arguments", message: "Invalid file_grep arguments.")
        }

        let query = (args.query ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !query.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "file_grep requires a non-empty query.")
        }
        let rawLimit = args.limit ?? Self.maxGrepResults
        let limit = (rawLimit <= 0 || rawLimit > Self.maxGrepResults) ? Self.maxGrepResults : rawLimit
        let isRegex = args.isRegex ?? false
        let caseSensitive = args.caseSensitive ?? false
        let globFilter = (args.glob ?? "").trimmingCharacters(in: .whitespacesAndNewlines)

        let compiledRegex: NSRegularExpression?
        if isRegex {
            let options: NSRegularExpression.Options = caseSensitive ? [] : [.caseInsensitive]
            do {
                compiledRegex = try NSRegularExpression(pattern: query, options: options)
            } catch {
                return .failure(for: request, code: "invalid_regex", message: "Invalid regular expression syntax.")
            }
        } else {
            compiledRegex = nil
        }

        let walkRoots: [(realPath: String, prefix: String)]
        do {
            walkRoots = try resolveWalkRoots(dirs: dirs, rawSubPath: args.path)
        } catch let secError as FileSecurityError {
            return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
        } catch {
            return .failure(for: request, code: "io_error", message: "Failed to resolve search roots.")
        }

        struct GrepCandidate: Sendable {
            let realPath: String
            let displayPath: String
        }
        struct GrepMatch: Sendable {
            let displayPath: String
            let lineNo: Int
            let snippet: String
        }

        let realRoots = FileSecurity.resolveRealAuthorizedRoots(dirs)
        var candidates: [GrepCandidate] = []
        var scanned = 0

        for root in walkRoots {
            if Task.isCancelled {
                return .failure(for: request, code: "canceled", message: "Content search was canceled.")
            }
            var st = stat()
            guard Darwin.fstatat(AT_FDCWD, root.realPath, &st, 0) == 0 else { continue }
            if (st.st_mode & S_IFMT) != S_IFDIR {
                if Int(st.st_size) <= Self.maxGrepFileBytes,
                   !FileSecurity.checkSensitivePath(root.realPath).blocked
                {
                    candidates.append(GrepCandidate(realPath: root.realPath, displayPath: root.prefix))
                }
                continue
            }

            var stack = [root.realPath]
            while let dir = stack.popLast() {
                if Task.isCancelled {
                    return .failure(for: request, code: "canceled", message: "Content search was canceled.")
                }
                guard let children = try? FileManager.default.contentsOfDirectory(atPath: dir) else { continue }
                for name in children {
                    scanned += 1
                    if scanned > Self.maxGlobScannedEntries {
                        stack.removeAll()
                        break
                    }
                    if FileSecurity.shouldIgnoreWalkEntry(name) { continue }
                    let childPath = (dir as NSString).appendingPathComponent(name)
                    if FileSecurity.checkSensitivePath(childPath).blocked { continue }

                    var lst = stat()
                    guard Darwin.lstat(childPath, &lst) == 0 else { continue }
                    let ftype = lst.st_mode & S_IFMT
                    let targetPath: String

                    if ftype == S_IFLNK {
                        guard let realTarget = resolveRealpath(childPath),
                              (try? FileSecurity.validateAuthorizedPath(realRoots: realRoots, realTarget: realTarget)) != nil
                        else { continue }
                        var tst = stat()
                        guard Darwin.fstatat(AT_FDCWD, realTarget, &tst, 0) == 0,
                              (tst.st_mode & S_IFMT) == S_IFREG,
                              Int(tst.st_size) <= Self.maxGrepFileBytes
                        else { continue }
                        targetPath = realTarget
                    } else if ftype == S_IFDIR {
                        stack.append(childPath)
                        continue
                    } else if ftype == S_IFREG {
                        guard Int(lst.st_size) <= Self.maxGrepFileBytes else { continue }
                        targetPath = childPath
                    } else {
                        continue
                    }

                    let relSlash = relativeSlashPath(fromRoot: root.realPath, target: childPath)
                    let display = "\(root.prefix)/\(relSlash)"
                    if !globFilter.isEmpty && !FileTextUtilities.matchGlobPattern(pattern: globFilter, relSlash: relSlash, displayPath: display) {
                        continue
                    }
                    candidates.append(GrepCandidate(realPath: targetPath, displayPath: display))
                }
            }
        }

        candidates.sort { $0.displayPath < $1.displayPath }

        let regexBox = compiledRegex.map(SendableRegexBox.init)
        let workerCount = min(Self.maxGrepWorkers, max(1, candidates.count))
        var allMatches: [GrepMatch] = []
        var regexTimedOut = false

        enum GrepTaskOutcome: Sendable {
            case matches([GrepMatch])
            case regexTimeout
        }

        if !candidates.isEmpty {
            await withTaskGroup(of: GrepTaskOutcome.self) { group in
                var nextIdx = 0
                let initialBatch = min(workerCount, candidates.count)
                for _ in 0..<initialBatch {
                    let cand = candidates[nextIdx]
                    nextIdx += 1
                    group.addTask {
                        let outcome = await self.grepSingleFileOffPool(
                            realPath: cand.realPath,
                            query: query,
                            caseSensitive: caseSensitive,
                            regexBox: regexBox,
                            maxPerFile: limit
                        )
                        switch outcome {
                        case .matches(let hits):
                            return .matches(hits.map { GrepMatch(displayPath: cand.displayPath, lineNo: $0.lineNo, snippet: $0.snippet) })
                        case .regexTimeout:
                            return .regexTimeout
                        }
                    }
                }

                while let outcome = await group.next() {
                    switch outcome {
                    case .regexTimeout:
                        regexTimedOut = true
                        group.cancelAll()
                        continue
                    case .matches(let fileHits):
                        for hit in fileHits {
                            if allMatches.count >= limit {
                                group.cancelAll()
                                break
                            }
                            allMatches.append(hit)
                        }
                    }
                    if regexTimedOut || allMatches.count >= limit || Task.isCancelled {
                        group.cancelAll()
                        continue
                    }
                    if nextIdx < candidates.count {
                        let cand = candidates[nextIdx]
                        nextIdx += 1
                        group.addTask {
                            let outcome = await self.grepSingleFileOffPool(
                                realPath: cand.realPath,
                                query: query,
                                caseSensitive: caseSensitive,
                                regexBox: regexBox,
                                maxPerFile: limit
                            )
                            switch outcome {
                            case .matches(let hits):
                                return .matches(hits.map { GrepMatch(displayPath: cand.displayPath, lineNo: $0.lineNo, snippet: $0.snippet) })
                            case .regexTimeout:
                                return .regexTimeout
                            }
                        }
                    }
                }
            }
        }

        if regexTimedOut {
            return .failure(
                for: request,
                code: "regex_timeout",
                message: "Regular expression search exceeded execution time budget (possible catastrophic backtracking)."
            )
        }

        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Content search was canceled.")
        }

        allMatches.sort { lhs, rhs in
            if lhs.displayPath != rhs.displayPath {
                return lhs.displayPath < rhs.displayPath
            }
            return lhs.lineNo < rhs.lineNo
        }

        if allMatches.isEmpty {
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "file_grep",
                ok: true,
                summary: "No matches found",
                content: "(no matches found)"
            )
        }

        var blocks: [String] = []
        blocks.reserveCapacity(allMatches.count)
        for m in allMatches {
            blocks.append("\(m.displayPath):\(m.lineNo)\n\(m.snippet)\n---")
        }
        let (content, truncated) = FileTextUtilities.truncateUTF83070(
            blocks.joined(separator: "\n"),
            maxRunes: FileTextUtilities.maxLocalOutputRunes
        )
        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "file_grep",
            ok: true,
            summary: "Found \(allMatches.count) matches",
            content: content,
            outputTruncated: truncated || allMatches.count >= limit
        )
    }

    private struct SendableRegexBox: @unchecked Sendable {
        let regex: NSRegularExpression
    }

    private enum GrepSingleFileOutcome: Sendable {
        case matches([(lineNo: Int, snippet: String)])
        case regexTimeout
    }

    private func grepSingleFileOffPool(
        realPath: String,
        query: String,
        caseSensitive: Bool,
        regexBox: SendableRegexBox?,
        maxPerFile: Int
    ) async -> GrepSingleFileOutcome {
        do {
            return try await grepGate.withPermit {
                let cancelFlag = OSAllocatedUnfairLock(initialState: false)
                return await withTaskCancellationHandler {
                    await withCheckedContinuation { continuation in
                        Self.grepWorkerQueue.async {
                            let outcome = Self.grepSingleFileBlocking(
                                realPath: realPath,
                                query: query,
                                caseSensitive: caseSensitive,
                                regexBox: regexBox,
                                maxPerFile: maxPerFile,
                                cancelFlag: cancelFlag
                            )
                            continuation.resume(returning: outcome)
                        }
                    }
                } onCancel: {
                    cancelFlag.withLock { $0 = true }
                }
            }
        } catch {
            return .matches([])
        }
    }

    private static func grepSingleFileBlocking(
        realPath: String,
        query: String,
        caseSensitive: Bool,
        regexBox: SendableRegexBox?,
        maxPerFile: Int,
        cancelFlag: OSAllocatedUnfairLock<Bool>
    ) -> GrepSingleFileOutcome {
        guard !cancelFlag.withLock({ $0 }) else { return .matches([]) }
        guard case .success(let raw) = readRegularFileBounded(
            path: realPath,
            maxBytes: maxGrepFileBytes,
            isCanceled: { cancelFlag.withLock { $0 } }
        ), !raw.isEmpty else {
            return .matches([])
        }

        let sniffCount = min(512, raw.count)
        if raw.prefix(sniffCount).contains(0) {
            return .matches([]) // Skip binary files.
        }

        let text = String(decoding: raw, as: UTF8.self).replacingOccurrences(of: "\r\n", with: "\n")
        let lines = text.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        var hits: [(lineNo: Int, snippet: String)] = []

        let fileStartNs = DispatchTime.now().uptimeNanoseconds
        let fileDeadlineNs = fileStartNs &+ grepFileBudgetNanoseconds

        for (idx, line) in lines.enumerated() {
            if cancelFlag.withLock({ $0 }) { break }

            let nowNs = DispatchTime.now().uptimeNanoseconds
            if regexBox != nil && nowNs >= fileDeadlineNs {
                return .regexTimeout
            }

            // Guard against catastrophic regex backtracking on minified giant lines.
            let candidateLine = line.count > maxGrepLineChars ? String(line.prefix(maxGrepLineChars)) : line
            let matched: Bool
            if let regex = regexBox?.regex {
                let lineDeadlineNs = min(fileDeadlineNs, nowNs &+ grepLineBudgetNanoseconds)
                let range = NSRange(location: 0, length: (candidateLine as NSString).length)
                var foundMatch = false
                var timedOut = false
                regex.enumerateMatches(in: candidateLine, options: [.reportProgress], range: range) { result, _, stop in
                    if cancelFlag.withLock({ $0 }) {
                        stop.pointee = true
                        return
                    }
                    if result != nil {
                        foundMatch = true
                        stop.pointee = true
                        return
                    }
                    if DispatchTime.now().uptimeNanoseconds >= lineDeadlineNs {
                        timedOut = true
                        stop.pointee = true
                    }
                }
                if timedOut {
                    return .regexTimeout
                }
                matched = foundMatch
            } else if caseSensitive {
                matched = candidateLine.contains(query)
            } else {
                matched = candidateLine.range(of: query, options: .caseInsensitive) != nil
            }

            guard matched else { continue }

            var ctxLines: [String] = []
            if idx > 0 {
                ctxLines.append("  L\(idx): \(trimGrepSnippetLine(lines[idx - 1]))")
            }
            ctxLines.append("> L\(idx + 1): \(trimGrepSnippetLine(line))")
            if idx + 1 < lines.count {
                ctxLines.append("  L\(idx + 2): \(trimGrepSnippetLine(lines[idx + 2 - 1]))")
            }
            hits.append((lineNo: idx + 1, snippet: ctxLines.joined(separator: "\n")))
            if hits.count >= maxPerFile {
                break
            }
        }
        return .matches(hits)
    }

    private static func trimGrepSnippetLine(_ line: String) -> String {
        let scalars = Array(line.unicodeScalars)
        guard scalars.count > 300 else { return line }
        return String(String.UnicodeScalarView(scalars.prefix(300))) + "..."
    }

    // MARK: - 7. file_read

    public func executeFileRead(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "File read was canceled.")
        }
        guard policy.allowFileRead else {
            return .failure(for: request, code: "disabled", message: "Local file read is disabled in Settings.")
        }
        let dirs = policy.resolvedAuthorizedDirs
        guard !dirs.isEmpty else {
            return .failure(for: request, code: "no_authorized_dirs", message: FileSecurityError.noAuthorizedDirs.userMessage)
        }

        struct ReadArgs: Decodable {
            let path: String?
            let offset: Int?
            let limit: Int?
            let startLine: Int?
            let endLine: Int?
            let pageStart: Int?
            let pageEnd: Int?

            enum CodingKeys: String, CodingKey {
                case path
                case offset
                case limit
                case startLine = "start_line"
                case endLine = "end_line"
                case pageStart = "page_start"
                case pageEnd = "page_end"
            }
        }

        let args: ReadArgs
        do {
            args = try request.decodeArguments(ReadArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_arguments", message: "Invalid file_read arguments.")
        }

        let rawPath = (args.path ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !rawPath.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "file_read requires a non-empty path.")
        }

        let resolved: ResolvedPath
        do {
            resolved = try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: rawPath,
                options: ResolveOptions(allowNonExistent: false, requireDir: false)
            )
        } catch let secError as FileSecurityError {
            return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
        } catch {
            return .failure(for: request, code: "io_error", message: "Failed to resolve file path.")
        }

        do {
            return try await pathLocks.withLock(forPath: resolved.realPath) {
                let raw: Data
                switch await Self.readRegularFileBoundedAsync(path: resolved.realPath, maxBytes: Self.maxDocReadBytes) {
                case .success(let data):
                    raw = data
                case .failure(let readErr):
                    return readErr.toToolResult(for: request)
                }

                let ext = (resolved.realPath as NSString).pathExtension.lowercased()

                // 1. Image branch (PNG / JPEG / WebP / GIF / HEIC / TIFF)
                if Self.isSupportedImage(data: raw, extension: ext) {
                    guard Self.isSafeImageDimensions(data: raw) else {
                        return .failure(
                            for: request,
                            code: "image_decode_failed",
                            message: "Image dimensions exceed safe decoding limits."
                        )
                    }
                    do {
                        let compressed = try await Self.compressImageOffPool(raw)
                        return WSToolResultPayload(
                            callID: request.callID,
                            approvalID: request.approvalID,
                            toolName: "file_read",
                            ok: true,
                            summary: "Read image \(resolved.displayPath) (\(compressed.width)x\(compressed.height))",
                            mediaType: compressed.mediaType,
                            imageBase64: compressed.data.base64EncodedString(),
                            targetRelPath: resolved.displayPath
                        )
                    } catch {
                        return .failure(for: request, code: "image_decode_failed", message: "Failed to decode or compress image file.")
                    }
                }

                // 2. PDF branch (native PDFKit, bounded concurrency + 200-page cap + 10s timeout)
                if Self.hasPDFMagic(raw) || ext == "pdf" {
                    return await self.extractPDFResultBounded(
                        data: raw,
                        resolved: resolved,
                        pageStart: args.pageStart,
                        pageEnd: args.pageEnd,
                        request: request
                    )
                }

                // 3. DOCX branch (pure-Swift ZIP + Compression + anti-XXE XMLParser)
                if ext == "docx" {
                    do {
                        let (extracted, truncated) = try DocxExtractor.extractText(from: raw)
                        let body = extracted.isEmpty ? "(Word document is empty)" : extracted
                        let (out, trunc2) = FileTextUtilities.truncateUTF83070(
                            body,
                            maxRunes: FileTextUtilities.maxLocalRawOutputRunes
                        )
                        return WSToolResultPayload(
                            callID: request.callID,
                            approvalID: request.approvalID,
                            toolName: "file_read",
                            ok: true,
                            summary: "Read Word document \(resolved.displayPath)",
                            content: out,
                            targetRelPath: resolved.displayPath,
                            outputTruncated: truncated || trunc2
                        )
                    } catch let docxError as DocxExtractionError {
                        let message: String
                        switch docxError {
                        case .invalidArchive(let m): message = m
                        case .zipBombRejected(let m): message = m
                        case .missingDocumentXML: message = "Invalid DOCX file: missing word/document.xml."
                        case .xmlParseFailed(let m): message = "Failed to parse DOCX XML: \(m)"
                        case .canceled: return .failure(for: request, code: "canceled", message: "DOCX read was canceled.")
                        }
                        return .failure(for: request, code: "docx_parse_failed", message: message)
                    } catch {
                        return .failure(for: request, code: "docx_parse_failed", message: "Failed to parse DOCX document.")
                    }
                }

                // 4. Text / code branch (max 10 MiB, NUL binary check, L0001: numbered pagination)
                if raw.count > Self.maxTextReadBytes {
                    return .failure(for: request, code: "file_too_large", message: "Text file exceeds 10 MiB read limit.")
                }
                let sniffLen = min(Self.textSniffBytes, raw.count)
                if raw.prefix(sniffLen).contains(0) {
                    return .failure(for: request, code: "binary_file", message: "Binary files cannot be read as plain text.")
                }

                let offset = max(1, args.offset ?? args.startLine ?? 1)
                let computedLimit: Int
                if let explicitLimit = args.limit, explicitLimit > 0 {
                    computedLimit = min(2000, explicitLimit)
                } else if let endLine = args.endLine, endLine >= offset {
                    computedLimit = min(2000, endLine - offset + 1)
                } else {
                    computedLimit = 500
                }

                let norm = String(decoding: raw, as: UTF8.self).replacingOccurrences(of: "\r\n", with: "\n")
                var lines = norm.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
                if norm.hasSuffix("\n") && lines.last == "" {
                    lines.removeLast()
                }
                let totalLines = lines.count
                if totalLines == 0 {
                    return WSToolResultPayload(
                        callID: request.callID,
                        approvalID: request.approvalID,
                        toolName: "file_read",
                        ok: true,
                        summary: "Read empty file \(resolved.displayPath)",
                        content: "(file is empty)",
                        targetRelPath: resolved.displayPath
                    )
                }

                let startIdx = offset - 1
                if startIdx >= totalLines {
                    return WSToolResultPayload(
                        callID: request.callID,
                        approvalID: request.approvalID,
                        toolName: "file_read",
                        ok: true,
                        summary: "File \(resolved.displayPath) has \(totalLines) lines",
                        content: "Start line \(offset) exceeds total line count (\(totalLines)).",
                        targetRelPath: resolved.displayPath
                    )
                }

                let endIdx = min(totalLines, startIdx + computedLimit)
                var outLines: [String] = []
                outLines.reserveCapacity(endIdx - startIdx + 2)
                outLines.append("# \(resolved.displayPath) (lines \(startIdx + 1)-\(endIdx) / \(totalLines))")
                for i in startIdx..<endIdx {
                    outLines.append(String(format: "L%04d: %@", i + 1, lines[i]))
                }
                if endIdx < totalLines {
                    outLines.append("...(\(totalLines - endIdx) more lines; pass offset=\(endIdx + 1) to continue)")
                }

                let (content, truncated) = FileTextUtilities.truncateUTF83070(
                    outLines.joined(separator: "\n"),
                    maxRunes: FileTextUtilities.maxLocalRawOutputRunes
                )
                return WSToolResultPayload(
                    callID: request.callID,
                    approvalID: request.approvalID,
                    toolName: "file_read",
                    ok: true,
                    summary: "Read \(resolved.displayPath) (lines \(startIdx + 1)-\(endIdx))",
                    content: content,
                    targetRelPath: resolved.displayPath,
                    outputTruncated: truncated
                )
            }
        } catch is CancellationError {
            return .failure(for: request, code: "canceled", message: "File read was canceled.")
        } catch {
            return .failure(for: request, code: "io_error", message: "Failed to acquire file lock.")
        }
    }

    // MARK: - 8. file_write

    public func executeFileWrite(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "File write was canceled.")
        }
        let dirs = policy.resolvedAuthorizedDirs
        guard !dirs.isEmpty else {
            return .failure(for: request, code: "no_authorized_dirs", message: FileSecurityError.noAuthorizedDirs.userMessage)
        }
        guard policy.allowFileWrite else {
            return .failure(for: request, code: "disabled", message: "Local file write is disabled in Settings.")
        }

        // Defense-in-depth: dry_run_diff is read-only precheck; commit requires approval_id in tiered mode.
        let approvalID = request.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !request.isDryRunDiff && policy.requiresApprovalForWriteTools && approvalID.isEmpty {
            return .failure(
                for: request,
                code: "approval_required",
                message: "Tiered permission mode requires user confirmation before writing local files."
            )
        }

        struct WriteArgs: Decodable {
            let path: String?
            let content: String?
            let expectedHash: String?

            enum CodingKeys: String, CodingKey {
                case path
                case content
                case expectedHash = "expected_hash"
            }
        }

        let args: WriteArgs
        do {
            args = try request.decodeArguments(WriteArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_arguments", message: "Invalid file_write arguments.")
        }

        let rawPath = (args.path ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !rawPath.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "file_write requires a non-empty path.")
        }
        let newContent = args.content ?? ""
        let newBytes = Data(newContent.utf8)
        if newBytes.count > Self.maxFileWriteBytes {
            return .failure(for: request, code: "content_too_large", message: "File content exceeds 2 MiB write limit.")
        }

        let resolved: ResolvedPath
        do {
            resolved = try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: rawPath,
                options: ResolveOptions(allowNonExistent: true, requireDir: false)
            )
            try FileSecurity.rejectEscapingSymlinkAncestors(path: resolved.realPath, authorizedDirs: dirs)
        } catch let secError as FileSecurityError {
            return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
        } catch {
            return .failure(for: request, code: "path_denied", message: "Target path validation failed.")
        }

        do {
            return try await pathLocks.withLock(forPath: resolved.realPath) {
                let expectedHash = (request.expectedHash?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap {
                    $0.isEmpty ? nil : $0
                } ?? (args.expectedHash?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap {
                    $0.isEmpty ? nil : $0
                }

                var opKind = "create"
                var existingContent = ""
                var existingPermissions: mode_t = 0o644
                var actualHash = FileTextUtilities.absentFileHashSentinel

                var lst = stat()
                if Darwin.lstat(resolved.realPath, &lst) == 0 {
                    let ftype = lst.st_mode & S_IFMT
                    if ftype == S_IFDIR {
                        return .failure(for: request, code: "is_directory", message: "Target path is a directory.")
                    }
                    if ftype == S_IFLNK {
                        do {
                            _ = try FileSecurity.resolveAndValidateFS(
                                dirs: dirs,
                                rawPath: resolved.realPath,
                                options: ResolveOptions(allowNonExistent: false, requireDir: false)
                            )
                        } catch let secError as FileSecurityError {
                            return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
                        } catch {
                            return .failure(for: request, code: "path_denied", message: "Symlink escapes authorized roots.")
                        }
                    }

                    switch await Self.readRegularFileBoundedAsync(path: resolved.realPath, maxBytes: Self.maxTextReadBytes) {
                    case .success(let oldData):
                        actualHash = FileTextUtilities.sha256Hex(oldData)
                        existingContent = String(decoding: oldData, as: UTF8.self)
                        let perm = lst.st_mode & 0o777
                        existingPermissions = perm == 0 ? 0o644 : perm
                        opKind = "overwrite"
                    case .failure(let readErr):
                        return readErr.toToolResult(for: request)
                    }
                } else if errno != ENOENT {
                    return .failure(for: request, code: "io_error", message: "Failed to inspect target file.")
                }

                if let expectedHash, actualHash != expectedHash {
                    return .failure(
                        for: request,
                        code: "hash_mismatch",
                        message: "Target file changed before commit (expected_hash mismatch)."
                    )
                }

                let diff = FileTextUtilities.computeUnifiedDiff(
                    relPath: resolved.displayPath,
                    oldText: existingContent,
                    newText: newContent
                )
                let uiMeta: [String: JSONValue] = [
                    "operation_kind": .string(opKind),
                    "target_rel_path": .string(resolved.displayPath),
                    "lines_added": .int(Int64(diff.linesAdded)),
                    "lines_removed": .int(Int64(diff.linesRemoved)),
                    "diff_total_lines": .int(Int64(diff.diffTotalLines)),
                    "expected_hash": .string(actualHash),
                    "reveal_path": .string(resolved.displayPath),
                ]

                if request.isDryRunDiff {
                    return WSToolResultPayload(
                        callID: request.callID,
                        approvalID: request.approvalID,
                        toolName: "file_write",
                        ok: true,
                        summary: "Precheck passed for \(resolved.displayPath) (+\(diff.linesAdded) / -\(diff.linesRemoved) lines)",
                        operationKind: opKind,
                        targetRelPath: resolved.displayPath,
                        linesAdded: diff.linesAdded,
                        linesRemoved: diff.linesRemoved,
                        diffTotalLines: diff.diffTotalLines,
                        diffPreview: diff.diffPreview,
                        expectedHash: actualHash,
                        revealPath: resolved.displayPath,
                        uiMeta: uiMeta
                    )
                }

                let writtenPath: ResolvedPath
                do {
                    writtenPath = try FileSecurity.atomicWriteWithinAuthorizedRoots(
                        targetPath: rawPath,
                        data: newBytes,
                        authorizedDirs: dirs,
                        createIntermediateDirs: true,
                        permissions: existingPermissions
                    )
                } catch let secError as FileSecurityError {
                    return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
                } catch {
                    return .failure(for: request, code: "io_error", message: "Atomic file write failed.")
                }

                let verb = opKind == "overwrite" ? "Overwrote" : "Created"
                var finalMeta = uiMeta
                finalMeta["target_rel_path"] = .string(writtenPath.displayPath)
                finalMeta["reveal_path"] = .string(writtenPath.displayPath)

                return WSToolResultPayload(
                    callID: request.callID,
                    approvalID: request.approvalID,
                    toolName: "file_write",
                    ok: true,
                    summary: "\(verb) \(writtenPath.displayPath)",
                    operationKind: opKind,
                    targetRelPath: writtenPath.displayPath,
                    linesAdded: diff.linesAdded,
                    linesRemoved: diff.linesRemoved,
                    diffTotalLines: diff.diffTotalLines,
                    diffPreview: diff.diffPreview,
                    revealPath: writtenPath.displayPath,
                    uiMeta: finalMeta
                )
            }
        } catch is CancellationError {
            return .failure(for: request, code: "canceled", message: "File write was canceled.")
        } catch {
            return .failure(for: request, code: "io_error", message: "Failed to acquire file lock.")
        }
    }

    // MARK: - 9. file_edit

    public func executeFileEdit(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "File edit was canceled.")
        }
        let dirs = policy.resolvedAuthorizedDirs
        guard !dirs.isEmpty else {
            return .failure(for: request, code: "no_authorized_dirs", message: FileSecurityError.noAuthorizedDirs.userMessage)
        }
        guard policy.allowFileWrite else {
            return .failure(for: request, code: "disabled", message: "Local file write is disabled in Settings.")
        }

        let approvalID = request.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !request.isDryRunDiff && policy.requiresApprovalForWriteTools && approvalID.isEmpty {
            return .failure(
                for: request,
                code: "approval_required",
                message: "Tiered permission mode requires user confirmation before editing local files."
            )
        }

        struct EditArgs: Decodable {
            let path: String?
            let oldText: String?
            let newText: String?
            let expectedHash: String?

            enum CodingKeys: String, CodingKey {
                case path
                case oldText = "old_text"
                case newText = "new_text"
                case expectedHash = "expected_hash"
            }
        }

        let args: EditArgs
        do {
            args = try request.decodeArguments(EditArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_arguments", message: "Invalid file_edit arguments.")
        }

        let rawPath = (args.path ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !rawPath.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "file_edit requires a non-empty path.")
        }
        let oldText = args.oldText ?? ""
        let newText = args.newText ?? ""
        guard !oldText.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "old_text must not be empty.")
        }
        guard oldText != newText else {
            return .failure(for: request, code: "invalid_arguments", message: "old_text and new_text are identical.")
        }
        if newText.utf8.count > Self.maxFileWriteBytes {
            return .failure(for: request, code: "content_too_large", message: "Replacement text exceeds 2 MiB limit.")
        }

        let resolved: ResolvedPath
        do {
            resolved = try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: rawPath,
                options: ResolveOptions(allowNonExistent: false, requireDir: false)
            )
            try FileSecurity.rejectEscapingSymlinkAncestors(path: resolved.realPath, authorizedDirs: dirs)
        } catch let secError as FileSecurityError {
            return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
        } catch {
            return .failure(for: request, code: "path_denied", message: "Target path validation failed.")
        }

        do {
            return try await pathLocks.withLock(forPath: resolved.realPath) {
                let rawOld: Data
                switch await Self.readRegularFileBoundedAsync(path: resolved.realPath, maxBytes: Self.maxFileWriteBytes) {
                case .success(let data):
                    rawOld = data
                case .failure(let readErr):
                    return readErr.toToolResult(for: request)
                }

                let sniffLen = min(Self.textSniffBytes, rawOld.count)
                if rawOld.prefix(sniffLen).contains(0) {
                    return .failure(for: request, code: "binary_file", message: "Binary files cannot be edited as text.")
                }

                let actualHash = FileTextUtilities.sha256Hex(rawOld)
                let expectedHash = (request.expectedHash?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap {
                    $0.isEmpty ? nil : $0
                } ?? (args.expectedHash?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap {
                    $0.isEmpty ? nil : $0
                }
                if let expectedHash, actualHash != expectedHash {
                    return .failure(
                        for: request,
                        code: "hash_mismatch",
                        message: "Target file changed before edit commit (expected_hash mismatch)."
                    )
                }

                let oldContent = String(decoding: rawOld, as: UTF8.self)
                let newContent: String
                switch FileTextUtilities.matchAndReplaceFileEdit(content: oldContent, oldText: oldText, newText: newText) {
                case .matched(let replaced):
                    newContent = replaced
                case .notFound(let detail):
                    return .failure(
                        for: request,
                        code: "old_text_not_found",
                        message: detail
                    )
                case .ambiguous(_, _, let detail):
                    return .failure(
                        for: request,
                        code: "old_text_ambiguous",
                        message: detail
                    )
                }

                let newBytes = Data(newContent.utf8)
                if newBytes.count > Self.maxFileWriteBytes {
                    return .failure(for: request, code: "content_too_large", message: "Edited file exceeds 2 MiB limit.")
                }

                let diff = FileTextUtilities.computeUnifiedDiff(
                    relPath: resolved.displayPath,
                    oldText: oldContent,
                    newText: newContent
                )
                let uiMeta: [String: JSONValue] = [
                    "operation_kind": .string("edit"),
                    "target_rel_path": .string(resolved.displayPath),
                    "lines_added": .int(Int64(diff.linesAdded)),
                    "lines_removed": .int(Int64(diff.linesRemoved)),
                    "diff_total_lines": .int(Int64(diff.diffTotalLines)),
                    "expected_hash": .string(actualHash),
                    "reveal_path": .string(resolved.displayPath),
                ]

                if request.isDryRunDiff {
                    return WSToolResultPayload(
                        callID: request.callID,
                        approvalID: request.approvalID,
                        toolName: "file_edit",
                        ok: true,
                        summary: "Precheck passed for \(resolved.displayPath) (+\(diff.linesAdded) / -\(diff.linesRemoved) lines)",
                        operationKind: "edit",
                        targetRelPath: resolved.displayPath,
                        linesAdded: diff.linesAdded,
                        linesRemoved: diff.linesRemoved,
                        diffTotalLines: diff.diffTotalLines,
                        diffPreview: diff.diffPreview,
                        expectedHash: actualHash,
                        revealPath: resolved.displayPath,
                        uiMeta: uiMeta
                    )
                }

                var st = stat()
                let existingMode: mode_t
                if Darwin.fstatat(AT_FDCWD, resolved.realPath, &st, 0) == 0, (st.st_mode & 0o777) != 0 {
                    existingMode = st.st_mode & 0o777
                } else {
                    existingMode = 0o644
                }

                let writtenPath: ResolvedPath
                do {
                    writtenPath = try FileSecurity.atomicWriteWithinAuthorizedRoots(
                        targetPath: rawPath,
                        data: newBytes,
                        authorizedDirs: dirs,
                        createIntermediateDirs: false,
                        permissions: existingMode
                    )
                } catch let secError as FileSecurityError {
                    return .failure(for: request, code: secError.protocolErrorCode, message: secError.userMessage)
                } catch {
                    return .failure(for: request, code: "io_error", message: "Atomic file edit failed.")
                }

                var finalMeta = uiMeta
                finalMeta["target_rel_path"] = .string(writtenPath.displayPath)
                finalMeta["reveal_path"] = .string(writtenPath.displayPath)

                return WSToolResultPayload(
                    callID: request.callID,
                    approvalID: request.approvalID,
                    toolName: "file_edit",
                    ok: true,
                    summary: "Edited \(writtenPath.displayPath)",
                    operationKind: "edit",
                    targetRelPath: writtenPath.displayPath,
                    linesAdded: diff.linesAdded,
                    linesRemoved: diff.linesRemoved,
                    diffTotalLines: diff.diffTotalLines,
                    diffPreview: diff.diffPreview,
                    revealPath: writtenPath.displayPath,
                    uiMeta: finalMeta
                )
            }
        } catch is CancellationError {
            return .failure(for: request, code: "canceled", message: "File edit was canceled.")
        } catch {
            return .failure(for: request, code: "io_error", message: "Failed to acquire file lock.")
        }
    }

    // MARK: - Private Helpers

    internal enum BoundedReadError: Error, Equatable, Sendable {
        case isDirectory
        case notRegularFile
        case symlinkBlocked
        case fileTooLarge
        case notFound
        case canceled
        case ioError

        func toToolResult(for request: WSToolInvokePayload) -> WSToolResultPayload {
            switch self {
            case .isDirectory:
                return .failure(for: request, code: "is_directory", message: "Target path is a directory.")
            case .notRegularFile:
                return .failure(for: request, code: "invalid_file", message: "Target path is not a regular file.")
            case .symlinkBlocked:
                return .failure(for: request, code: "path_denied", message: "Symbolic link cannot be opened directly.")
            case .fileTooLarge:
                return .failure(for: request, code: "file_too_large", message: "Target file exceeds maximum read size.")
            case .notFound:
                return .failure(for: request, code: "not_found", message: "Target file does not exist.")
            case .canceled:
                return .failure(for: request, code: "canceled", message: "File read was canceled.")
            case .ioError:
                return .failure(for: request, code: "io_error", message: "Failed to read target file.")
            }
        }
    }

    internal static func readRegularFileBounded(
        path: String,
        maxBytes: Int,
        isCanceled: () -> Bool = { false }
    ) -> Result<Data, BoundedReadError> {
        if isCanceled() { return .failure(.canceled) }

        // Open with O_NOFOLLOW (defeats TOCTOU symlink swap), O_NONBLOCK (never blocks on FIFO/pipe),
        // and O_CLOEXEC (never leaks fd to spawned child shells).
        let fd = Darwin.open(path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard fd >= 0 else {
            let err = errno
            if err == ENOENT { return .failure(.notFound) }
            if err == ELOOP { return .failure(.symlinkBlocked) }
            if err == EISDIR { return .failure(.isDirectory) }
            return .failure(.ioError)
        }
        defer { _ = Darwin.close(fd) }

        var st = stat()
        guard Darwin.fstat(fd, &st) == 0 else {
            return .failure(.ioError)
        }
        let ftype = st.st_mode & S_IFMT
        if ftype == S_IFDIR {
            return .failure(.isDirectory)
        }
        if ftype != S_IFREG {
            return .failure(.notRegularFile)
        }
        if maxBytes > 0 && Int64(st.st_size) > Int64(maxBytes) {
            return .failure(.fileTooLarge)
        }

        var result = Data()
        if st.st_size > 0 && st.st_size <= maxBytes {
            result.reserveCapacity(Int(st.st_size))
        }
        var buf = [UInt8](repeating: 0, count: 64 * 1024)
        while true {
            if isCanceled() { return .failure(.canceled) }
            let n: Int = buf.withUnsafeMutableBytes { raw in
                guard let base = raw.baseAddress else { return 0 }
                while true {
                    let rc = Darwin.read(fd, base, raw.count)
                    if rc < 0 && errno == EINTR { continue }
                    return rc
                }
            }
            if n < 0 { return .failure(.ioError) }
            if n == 0 { break }
            if maxBytes > 0 && result.count + n > maxBytes {
                return .failure(.fileTooLarge)
            }
            result.append(contentsOf: buf[0..<n])
        }
        return .success(result)
    }

    private static func readRegularFileBoundedAsync(
        path: String,
        maxBytes: Int
    ) async -> Result<Data, BoundedReadError> {
        let cancelFlag = OSAllocatedUnfairLock(initialState: false)
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                Self.blockingIOQueue.async {
                    let outcome = Self.readRegularFileBounded(
                        path: path,
                        maxBytes: maxBytes,
                        isCanceled: { cancelFlag.withLock { $0 } }
                    )
                    continuation.resume(returning: outcome)
                }
            }
        } onCancel: {
            cancelFlag.withLock { $0 = true }
        }
    }

    private static func compressImageOffPool(_ raw: Data) async throws -> CompressedImage {
        try await withCheckedThrowingContinuation { continuation in
            Self.blockingIOQueue.async {
                do {
                    let compressed = try ImageBudgetCompressor.compressToBudget(
                        imageData: raw,
                        maxBytes: ImageBudgetCompressor.defaultMaxBytes
                    )
                    continuation.resume(returning: compressed)
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    private func resolveWalkRoots(
        dirs: [AuthorizedDir],
        rawSubPath: String?
    ) throws -> [(realPath: String, prefix: String)] {
        if let sub = rawSubPath?.trimmingCharacters(in: .whitespacesAndNewlines), !sub.isEmpty {
            let resolved = try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: sub,
                options: ResolveOptions(allowNonExistent: false, requireDir: false)
            )
            return [(realPath: resolved.realPath, prefix: resolved.displayPath)]
        }

        var roots: [(realPath: String, prefix: String)] = []
        for dir in dirs {
            guard let real = resolveRealpath(dir.path) else { continue }
            if FileSecurity.checkSensitivePath(real).blocked { continue }
            roots.append((realPath: real, prefix: dir.alias))
        }
        return roots
    }

    private func resolveRealpath(_ path: String) -> String? {
        guard let cstr = Darwin.realpath(path, nil) else { return nil }
        defer { free(cstr) }
        return FileSecurity.posixPathClean(String(cString: cstr))
    }

    private func relativeSlashPath(fromRoot root: String, target: String) -> String {
        let prefix = root.hasSuffix("/") ? root : root + "/"
        if target.hasPrefix(prefix) {
            return String(target.dropFirst(prefix.count))
        }
        return (target as NSString).lastPathComponent
    }

    private static func hasPDFMagic(_ data: Data) -> Bool {
        data.count >= 5 && data.prefix(5) == Data("%PDF-".utf8)
    }

    private static func isSupportedImage(data: Data, extension ext: String) -> Bool {
        if data.count >= 8 && Array(data.prefix(8)) == [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A] {
            return true // PNG
        }
        if data.count >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
            return true // JPEG
        }
        if data.count >= 12 && data.prefix(4) == Data("RIFF".utf8) && data[8..<12] == Data("WEBP".utf8) {
            return true // WebP
        }
        if data.count >= 6 && (data.prefix(6) == Data("GIF87a".utf8) || data.prefix(6) == Data("GIF89a".utf8)) {
            return true // GIF
        }
        if ["heic", "heif", "tiff", "tif", "bmp"].contains(ext) {
            return true
        }
        return false
    }

    private func extractPDFResultBounded(
        data: Data,
        resolved: ResolvedPath,
        pageStart: Int?,
        pageEnd: Int?,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        do {
            return try await pdfGate.withPermit {
                let cancelFlag = OSAllocatedUnfairLock(initialState: false)
                let deadlineNs = DispatchTime.now().uptimeNanoseconds
                    &+ UInt64(Self.pdfExtractionTimeoutSeconds * 1_000_000_000.0)
                return await withTaskCancellationHandler {
                    await withCheckedContinuation { continuation in
                        Self.pdfWorkerQueue.async {
                            let res = Self.extractPDFResultBlocking(
                                data: data,
                                resolved: resolved,
                                pageStart: pageStart,
                                pageEnd: pageEnd,
                                request: request,
                                deadlineNs: deadlineNs,
                                cancelFlag: cancelFlag
                            )
                            continuation.resume(returning: res)
                        }
                    }
                } onCancel: {
                    cancelFlag.withLock { $0 = true }
                }
            }
        } catch is CancellationError {
            return .failure(for: request, code: "canceled", message: "PDF read was canceled.")
        } catch {
            return .failure(for: request, code: "pdf_parse_failed", message: "Failed to schedule PDF extraction.")
        }
    }

    private static func extractPDFResultBlocking(
        data: Data,
        resolved: ResolvedPath,
        pageStart: Int?,
        pageEnd: Int?,
        request: WSToolInvokePayload,
        deadlineNs: UInt64,
        cancelFlag: OSAllocatedUnfairLock<Bool>
    ) -> WSToolResultPayload {
        if cancelFlag.withLock({ $0 }) {
            return .failure(for: request, code: "canceled", message: "PDF read was canceled.")
        }
        guard let doc = PDFDocument(data: data) else {
            return .failure(for: request, code: "pdf_parse_failed", message: "Failed to open PDF document.")
        }
        let totalPages = doc.pageCount
        guard totalPages > 0 else {
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "file_read",
                ok: true,
                summary: "Read PDF \(resolved.displayPath) (0 pages)",
                content: "(PDF document contains no pages)",
                targetRelPath: resolved.displayPath
            )
        }

        if let reqStart = pageStart, reqStart > totalPages {
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "file_read",
                ok: true,
                summary: "PDF \(resolved.displayPath) has \(totalPages) pages",
                content: "Requested page_start \(reqStart) exceeds total PDF page count (\(totalPages)).",
                targetRelPath: resolved.displayPath
            )
        }

        let start = max(1, pageStart ?? 1)
        let requestedEnd: Int
        if let reqEnd = pageEnd {
            requestedEnd = max(start, min(totalPages, reqEnd))
        } else {
            requestedEnd = totalPages
        }
        let cappedEnd = min(requestedEnd, start + maxPDFPagesPerCall - 1)
        let pageCapTruncated = cappedEnd < requestedEnd

        var assembled = ""
        var byteTruncated = false

        for pageNum in start...cappedEnd {
            if cancelFlag.withLock({ $0 }) {
                return .failure(for: request, code: "canceled", message: "PDF read was canceled.")
            }
            if DispatchTime.now().uptimeNanoseconds >= deadlineNs {
                return .failure(
                    for: request,
                    code: "timeout",
                    message: "PDF text extraction exceeded \(Int(pdfExtractionTimeoutSeconds))s budget."
                )
            }
            guard let page = doc.page(at: pageNum - 1),
                  let pageText = page.string?.trimmingCharacters(in: .whitespacesAndNewlines),
                  !pageText.isEmpty
            else {
                continue
            }
            let block = "--- Page \(pageNum) ---\n\(pageText)"
            if !assembled.isEmpty { assembled.append("\n\n") }
            let remaining = DocxExtractor.maxExtractedUTF8Bytes - assembled.utf8.count
            if remaining <= 0 {
                byteTruncated = true
                break
            }
            if block.utf8.count > remaining {
                assembled.append(FileTextUtilities.truncateUTF8Bytes(block, maxBytes: remaining))
                byteTruncated = true
                break
            }
            assembled.append(block)
        }

        if pageCapTruncated && !byteTruncated {
            let notice = "...(capped at \(maxPDFPagesPerCall) pages per call; pass page_start=\(cappedEnd + 1) to continue)"
            if !assembled.isEmpty { assembled.append("\n\n") }
            assembled.append(notice)
        }

        let body = assembled.isEmpty
            ? "(No selectable text extracted from PDF; it may be scanned or encrypted)"
            : assembled
        let (out, trunc2) = FileTextUtilities.truncateUTF83070(
            body,
            maxRunes: FileTextUtilities.maxLocalRawOutputRunes
        )
        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "file_read",
            ok: true,
            summary: "Read PDF \(resolved.displayPath) (pages \(start)-\(cappedEnd) / \(totalPages))",
            content: out,
            targetRelPath: resolved.displayPath,
            outputTruncated: pageCapTruncated || byteTruncated || trunc2
        )
    }
}
