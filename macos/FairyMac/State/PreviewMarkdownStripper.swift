import Foundation

/// 1:1 Swift port of `shared/textutil/preview.go` (`StripMarkdownForPreview`).
/// Converts Markdown into clean, single-line plain text suitable for sidebar previews,
/// search snippets, and SSE preview payloads while preserving:
/// - bracket prefixes such as `[Image]`, `[Document]`, `[Pending question]` and localized equivalents
/// - underscores inside identifiers (`foo_bar_baz`, `allow_shell_exec`, `max_age_hours`)
/// - arithmetic multiplication with spaces (`2 * 3 = 6`)
/// - code comparisons & generics (`a<b && c>d`, `Vec<A>`, `Map<K, V>`, `Box<B>`, `Pin<P>`)
/// - strict linear O(n) execution even on 100KB+ unpaired emphasis streams.
public enum PreviewMarkdownStripper {
    private struct CompiledRegex: @unchecked Sendable {
        let regex: NSRegularExpression

        init(_ pattern: String, options: NSRegularExpression.Options = []) {
            do {
                self.regex = try NSRegularExpression(pattern: pattern, options: options)
            } catch {
                fatalError("Invalid PreviewMarkdownStripper regex pattern: \(pattern) -> \(error)")
            }
        }

        func replacingAll(in string: String, with template: String) -> String {
            let range = NSRange(string.startIndex..<string.endIndex, in: string)
            return regex.stringByReplacingMatches(in: string, options: [], range: range, withTemplate: template)
        }

        func matches(in string: String) -> [NSRange] {
            let range = NSRange(string.startIndex..<string.endIndex, in: string)
            return regex.matches(in: string, options: [], range: range).map(\.range)
        }
    }

    // Fenced code blocks (``` or ~~~), both closed and unclosed due to truncation.
    private static let reFenceBacktickClosed = CompiledRegex("```[^\\n]*\\n(.*?)\\n?[ \\t]*```", options: [.dotMatchesLineSeparators])
    private static let reFenceTildeClosed = CompiledRegex("~~~[^\\n]*\\n(.*?)\\n?[ \\t]*~~~", options: [.dotMatchesLineSeparators])
    private static let reFenceBacktickUnclosed = CompiledRegex("```[^\\n]*\\n(.*)$", options: [.dotMatchesLineSeparators])
    private static let reFenceTildeUnclosed = CompiledRegex("~~~[^\\n]*\\n(.*)$", options: [.dotMatchesLineSeparators])
    private static let reFenceBacktickInline = CompiledRegex("`{3,}([^`]+)`{3,}")
    private static let reFenceBacktickTail = CompiledRegex("`{3,}[a-zA-Z0-9_+#.-]*(?:\\.{3}|\u{2026})?[ \\t]*$")
    private static let reFenceTildeTail = CompiledRegex("~{3,}[a-zA-Z0-9_+#.-]*(?:\\.{3}|\u{2026})?[ \\t]*$")
    private static let reFenceBacktickFlat = CompiledRegex("(^|\\s)`{3,}(?:[a-zA-Z][a-zA-Z0-9_+#.-]{0,15})?(?:\\s|$)")
    private static let reFenceTildeFlat = CompiledRegex("(^|\\s)~{3,}(?:[a-zA-Z][a-zA-Z0-9_+#.-]{0,15})?(?:\\s|$)")

    // Common inline and break HTML tags with valid key=value attributes.
    private static let htmlAttrPattern = #"(?:\s+[a-zA-Z_:][-a-zA-Z0-9_:.]*\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>`&]+))"#
    private static let reHTMLBreakTags = CompiledRegex(
        "<(?:/(?:br|p|div|hr|li|tr|td|th|pre)\\s*|(?:br|p|div|hr|li|tr|td|th|pre)\(htmlAttrPattern)*\\s*/?)>",
        options: [.caseInsensitive]
    )
    private static let reHTMLInlineTags = CompiledRegex(
        "<(?:/(?:b|strong|i|em|u|s|del|code|span|sub|sup|small|mark|a)\\s*|a\(htmlAttrPattern)+\\s*/?|(?:b|strong|i|em|u|s|del|code|span|sub|sup|small|mark)\(htmlAttrPattern)*\\s*/?)>",
        options: [.caseInsensitive]
    )

    // Markdown images and links (complete and truncated at tail, supporting one level of balanced parens in URLs).
    private static let reMDImage = CompiledRegex(#"!\[([^\]]*)\]\((?:\([^()\s]*\)|[^()\s])*(?:[ \t]+"[^"]*")?\)"#)
    private static let reMDImageTruncated = CompiledRegex(#"!\[([^\]]*)\]\((?:\([^()\s]*\)|[^()\s])*\(?[^()\s]*$"#)
    private static let reMDLink = CompiledRegex(#"\[([^\]]+)\]\((?:\([^()\s]*\)|[^()\s])*(?:[ \t]+"[^"]*")?\)"#)
    private static let reMDLinkTruncated = CompiledRegex(#"\[([^\]]+)\]\((?:\([^()\s]*\)|[^()\s])*\(?[^()\s]*$"#)

    // Inline code spans.
    private static let reMDInlineCode = CompiledRegex("`+([^`]+)`+")

    // Markdown tables.
    private static let reMDTableSepLine = CompiledRegex(
        #"^[ \t]*\|?(?:[ \t]*:?-{2,}:?[ \t]*\|)+[ \t]*:?-{2,}:?[ \t]*\|?[ \t]*$"#,
        options: [.anchorsMatchLines]
    )
    private static let reMDTableSepSingleLine = CompiledRegex(
        #"^[ \t]*\|?[ \t]*:?-{3,}:?[ \t]*\|?[ \t]*$"#,
        options: [.anchorsMatchLines]
    )
    private static let reMDTableSepInline = CompiledRegex(#"\|[ \t]*:?-{2,}:?[ \t]*(?:\|[ \t]*:?-{2,}:?[ \t]*)+\|?"#)

    // Line-start block markers.
    private static let reLineBlockquote = CompiledRegex(#"^[ \t]*>[ \t]?"#)
    private static let reLineHeading = CompiledRegex(#"^[ \t]{0,3}#{1,6}(?:[ \t]+|$)"#)
    private static let reLineTaskList = CompiledRegex(#"^[ \t]*[-*+][ \t]+\[[ xX]\][ \t]+"#)
    private static let reLineUnordered = CompiledRegex(#"^[ \t]*[-*+][ \t]+"#)
    private static let reLineOrdered = CompiledRegex(#"^[ \t]*\d+[.)][ \t]+"#)

    public static func strip(_ raw: String) -> String {
        guard !raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return ""
        }

        var s = stripHiddenProtocolTags(raw)
        guard !s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return ""
        }

        s = s.replacingOccurrences(of: "\r\n", with: "\n")
        s = s.replacingOccurrences(of: "\r", with: "\n")

        // 1. Fenced code blocks.
        let hasBacktickFence = s.contains("```")
        let hasTildeFence = s.contains("~~~")
        if hasBacktickFence || hasTildeFence {
            if hasBacktickFence {
                s = reFenceBacktickClosed.replacingAll(in: s, with: " $1 ")
            }
            if hasTildeFence {
                s = reFenceTildeClosed.replacingAll(in: s, with: " $1 ")
            }
            if hasBacktickFence {
                s = reFenceBacktickUnclosed.replacingAll(in: s, with: " $1 ")
            }
            if hasTildeFence {
                s = reFenceTildeUnclosed.replacingAll(in: s, with: " $1 ")
            }
            if hasBacktickFence {
                s = reFenceBacktickInline.replacingAll(in: s, with: " $1 ")
                s = reFenceBacktickTail.replacingAll(in: s, with: "")
            }
            if hasTildeFence {
                s = reFenceTildeTail.replacingAll(in: s, with: "")
            }
            if hasBacktickFence {
                s = reFenceBacktickFlat.replacingAll(in: s, with: " ")
            }
            if hasTildeFence {
                s = reFenceTildeFlat.replacingAll(in: s, with: " ")
            }
            if hasBacktickFence {
                s = s.replacingOccurrences(of: "```", with: " ")
            }
            if hasTildeFence {
                s = s.replacingOccurrences(of: "~~~", with: " ")
            }
        }

        // 2. Common HTML break and inline formatting tags.
        s = stripHTMLTags(s)

        // 3. Markdown images first, then links.
        if s.contains("](") {
            s = reMDImage.replacingAll(in: s, with: "$1")
            s = reMDImageTruncated.replacingAll(in: s, with: "$1")
            s = reMDLink.replacingAll(in: s, with: "$1")
            s = reMDLinkTruncated.replacingAll(in: s, with: "$1")
        }

        // 4. Inline code spans and orphaned backticks.
        if s.contains("`") {
            s = reMDInlineCode.replacingAll(in: s, with: "$1")
            s = s.replacingOccurrences(of: "`", with: "")
        }

        // 5. Table separator rows and cell pipes.
        if s.contains("|") {
            s = reMDTableSepLine.replacingAll(in: s, with: "")
            if s.contains("---") {
                s = reMDTableSepSingleLine.replacingAll(in: s, with: "")
            }
            s = reMDTableSepInline.replacingAll(in: s, with: " ")
            s = s.replacingOccurrences(of: "|", with: " ")
        } else if s.contains("---") {
            s = reMDTableSepSingleLine.replacingAll(in: s, with: "")
        }

        // 6. Per-line horizontal rules and block prefixes.
        var lines = s.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        for idx in lines.indices {
            if isHorizontalRuleLine(lines[idx]) {
                lines[idx] = ""
            } else {
                lines[idx] = stripLinePrefixes(lines[idx])
            }
        }
        s = lines.joined(separator: "\n")

        // 7. Bold, strikethrough, double-underscore, paired italic *text*, and boundary _text_.
        if s.contains("**") {
            s = s.replacingOccurrences(of: "***", with: "")
            s = s.replacingOccurrences(of: "**", with: "")
        }
        if s.contains("~~") {
            s = s.replacingOccurrences(of: "~~", with: "")
        }
        s = stripDoubleUnderscore(s)
        s = stripPairedStarItalic(s)
        s = stripBoundaryUnderscoreItalic(s)

        // 8. Collapse all whitespace/newlines into single spaces.
        return collapseWhitespaceFields(s)
    }

    // MARK: - Helpers

    private static func stripHTMLTags(_ input: String) -> String {
        guard input.contains("<") else { return input }
        var s = replaceHTMLTags(input, regex: reHTMLBreakTags, replacement: " ")
        s = replaceHTMLTags(s, regex: reHTMLInlineTags, replacement: "")
        return s
    }

    private static func replaceHTMLTags(_ s: String, regex: CompiledRegex, replacement: String) -> String {
        let matches = regex.matches(in: s)
        guard !matches.isEmpty else { return s }

        let ns = s as NSString
        var lowerNS: NSString?
        var lastClose = Array(repeating: -2, count: 26)
        var out = ""
        out.reserveCapacity(s.count)
        var lastLocation = 0

        for m in matches {
            let start = m.location
            let end = m.location + m.length

            // Protect generic type parameters and code comparisons (Box<B>, Pin<P>, a<b>c).
            if m.length == 3, start > 0 {
                let prevUnit = ns.character(at: start - 1)
                let midUnit = ns.character(at: start + 1)
                if isASCIIWordUTF16(prevUnit) && midUnit != 0x2F /* '/' */ {
                    if midUnit >= 0x41 && midUnit <= 0x5A {
                        continue
                    }
                    if midUnit >= 0x61 && midUnit <= 0x7A {
                        let idx = Int(midUnit - 0x61)
                        if lastClose[idx] == -2 {
                            if lowerNS == nil {
                                lowerNS = s.lowercased() as NSString
                            }
                            let needle = "</\(Character(UnicodeScalar(midUnit)!))>"
                            let found = lowerNS!.range(of: needle, options: .backwards)
                            lastClose[idx] = found.location == NSNotFound ? -1 : found.location
                        }
                        if lastClose[idx] < end {
                            continue
                        }
                    }
                }
            }

            if start > lastLocation {
                out.append(ns.substring(with: NSRange(location: lastLocation, length: start - lastLocation)))
            }
            out.append(replacement)
            lastLocation = end
        }

        if lastLocation == 0 {
            return s
        }
        if lastLocation < ns.length {
            out.append(ns.substring(from: lastLocation))
        }
        return out
    }

    private static func stripHiddenProtocolTags(_ raw: String) -> String {
        guard !raw.isEmpty, raw.contains("<") else { return raw }
        var s = raw

        if s.contains("<fairy_") {
            for selfClosing in ["<fairy_no_output/>", "<fairy_no_output />"] {
                s = s.replacingOccurrences(of: selfClosing, with: "")
            }
            for tag in ["fairy_status", "fairy_internal", "fairy_notification"] {
                let openTag = "<\(tag)>"
                let closeTag = "</\(tag)>"
                while let openRange = s.range(of: openTag) {
                    if let closeRange = s.range(of: closeTag, range: openRange.upperBound..<s.endIndex) {
                        s.removeSubrange(openRange.lowerBound..<closeRange.upperBound)
                    } else {
                        s.removeSubrange(openRange.lowerBound..<s.endIndex)
                        break
                    }
                }
            }
        }

        if s.contains("</fairy_") {
            for closeTag in ["</fairy_status>", "</fairy_internal>", "</fairy_notification>"] {
                s = s.replacingOccurrences(of: closeTag, with: "")
            }
        }

        // Strip partial opening or closing protocol tag at the tail (require >= 3 chars).
        if let ltIndex = s.lastIndex(of: "<") {
            let tail = String(s[ltIndex..<s.endIndex])
            if tail.count >= 3 {
                let candidates = [
                    "<fairy_status>", "</fairy_status>",
                    "<fairy_internal>", "</fairy_internal>",
                    "<fairy_notification>", "</fairy_notification>",
                    "<fairy_no_output/>", "<fairy_no_output />",
                ]
                if candidates.contains(where: { $0.hasPrefix(tail) }) {
                    s = String(s[s.startIndex..<ltIndex])
                }
            }
        }
        return s
    }

    private static func isHorizontalRuleLine(_ line: String) -> Bool {
        var count = 0
        for scalar in line.unicodeScalars {
            switch scalar {
            case " ", "\t":
                continue
            case "-", "*", "_":
                count += 1
            default:
                return false
            }
        }
        return count >= 3
    }

    private static func stripLinePrefixes(_ line: String) -> String {
        var cur = line
        for _ in 0..<4 {
            var next = cur
            next = reLineBlockquote.replacingAll(in: next, with: "")
            next = reLineHeading.replacingAll(in: next, with: "")
            next = reLineTaskList.replacingAll(in: next, with: "")
            next = reLineUnordered.replacingAll(in: next, with: "")
            next = reLineOrdered.replacingAll(in: next, with: "")
            if next == cur {
                break
            }
            cur = next
        }
        return cur
    }

    private static func isASCIIWord(_ scalar: UnicodeScalar) -> Bool {
        let v = scalar.value
        return (v >= 0x61 && v <= 0x7A) || (v >= 0x41 && v <= 0x5A) || (v >= 0x30 && v <= 0x39)
    }

    private static func isASCIIWordUTF16(_ unit: unichar) -> Bool {
        (unit >= 0x61 && unit <= 0x7A) || (unit >= 0x41 && unit <= 0x5A) || (unit >= 0x30 && unit <= 0x39)
    }

    private static func isSpaceScalar(_ scalar: UnicodeScalar) -> Bool {
        scalar.properties.isWhitespace
    }

    private static func stripDoubleUnderscore(_ s: String) -> String {
        guard s.contains("__") else { return s }
        let scalars = Array(s.unicodeScalars)
        let n = scalars.count
        var out = String.UnicodeScalarView()
        out.reserveCapacity(n)
        var i = 0
        while i < n {
            if i + 1 < n, scalars[i] == "_", scalars[i + 1] == "_" {
                let prevWord = i > 0 && isASCIIWord(scalars[i - 1])
                let nextWord = i + 2 < n && isASCIIWord(scalars[i + 2])
                if prevWord && nextWord {
                    out.append("_")
                    out.append("_")
                }
                i += 2
                continue
            }
            out.append(scalars[i])
            i += 1
        }
        return String(out)
    }

    private static func stripPairedStarItalic(_ s: String) -> String {
        guard s.contains("*") else { return s }
        let scalars = Array(s.unicodeScalars)
        let n = scalars.count
        var out = String.UnicodeScalarView()
        out.reserveCapacity(n)
        var noCloserUntil = -1
        var i = 0
        while i < n {
            if i >= noCloserUntil,
               scalars[i] == "*",
               i + 1 < n,
               !isSpaceScalar(scalars[i + 1]),
               scalars[i + 1] != "*" {
                var closeIdx = -1
                var lineEnd = n
                var j = i + 1
                while j < n {
                    if scalars[j] == "\n" {
                        lineEnd = j
                        break
                    }
                    if scalars[j] == "*", !isSpaceScalar(scalars[j - 1]), scalars[j - 1] != "*" {
                        closeIdx = j
                        break
                    }
                    j += 1
                }
                if closeIdx > i + 1 {
                    for k in (i + 1)..<closeIdx {
                        out.append(scalars[k])
                    }
                    i = closeIdx + 1
                    continue
                }
                noCloserUntil = lineEnd
            }
            out.append(scalars[i])
            i += 1
        }
        return String(out)
    }

    private static func stripBoundaryUnderscoreItalic(_ s: String) -> String {
        guard s.contains("_") else { return s }
        let scalars = Array(s.unicodeScalars)
        let n = scalars.count
        var out = String.UnicodeScalarView()
        out.reserveCapacity(n)
        var noCloserUntil = -1
        var i = 0
        while i < n {
            if i >= noCloserUntil, scalars[i] == "_" {
                let prevWord = i > 0 && isASCIIWord(scalars[i - 1])
                if !prevWord, i + 1 < n, !isSpaceScalar(scalars[i + 1]), scalars[i + 1] != "_" {
                    var closeIdx = -1
                    var lineEnd = n
                    var j = i + 1
                    while j < n {
                        if scalars[j] == "\n" {
                            lineEnd = j
                            break
                        }
                        if scalars[j] == "_" {
                            let nextWord = j + 1 < n && isASCIIWord(scalars[j + 1])
                            if !isSpaceScalar(scalars[j - 1]), scalars[j - 1] != "_", !nextWord {
                                closeIdx = j
                                break
                            }
                        }
                        j += 1
                    }
                    if closeIdx > i + 1 {
                        for k in (i + 1)..<closeIdx {
                            out.append(scalars[k])
                        }
                        i = closeIdx + 1
                        continue
                    }
                    noCloserUntil = lineEnd
                }
            }
            out.append(scalars[i])
            i += 1
        }
        return String(out)
    }

    private static func collapseWhitespaceFields(_ s: String) -> String {
        var result = String.UnicodeScalarView()
        result.reserveCapacity(s.unicodeScalars.count)
        var inWhitespace = false
        var hasContent = false

        for scalar in s.unicodeScalars {
            if scalar.properties.isWhitespace {
                inWhitespace = true
            } else {
                if inWhitespace && hasContent {
                    result.append(" ")
                }
                result.append(scalar)
                inWhitespace = false
                hasContent = true
            }
        }
        return String(result)
    }
}
