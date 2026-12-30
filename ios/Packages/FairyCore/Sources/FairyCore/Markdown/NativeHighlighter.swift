import Foundation

public enum HighlightTokenKind: String, Sendable, Equatable, Hashable {
    case plain
    case keyword
    case type
    case string
    case number
    case comment
    case function
    case property
    case `operator`
    case punctuation
    case diffAdded
    case diffRemoved
    case diffHeader
}

public struct HighlightToken: Sendable, Equatable {
    public let kind: HighlightTokenKind
    public let range: Range<String.Index>

    public init(kind: HighlightTokenKind, range: Range<String.Index>) {
        self.kind = kind
        self.range = range
    }
}

public enum HighlightLanguage: String, CaseIterable, Sendable, Equatable, Hashable {
    case swift
    case go
    case python
    case typescript
    case javascript
    case json
    case sql
    case bash
    case yaml
    case rust
    case html
    case css
    case diff
    case plain

    public static func normalize(_ raw: String?) -> HighlightLanguage {
        guard let raw else { return .plain }
        switch raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "swift": return .swift
        case "go", "golang": return .go
        case "py", "python", "python3": return .python
        case "ts", "tsx", "typescript": return .typescript
        case "js", "jsx", "javascript", "mjs", "cjs": return .javascript
        case "json", "jsonc": return .json
        case "sql", "postgres", "postgresql", "sqlite", "mysql": return .sql
        case "sh", "bash", "zsh", "shell", "console": return .bash
        case "yml", "yaml": return .yaml
        case "rs", "rust": return .rust
        case "html", "htm", "xml", "svg": return .html
        case "css", "scss", "less": return .css
        case "diff", "patch": return .diff
        default: return .plain
        }
    }
}

/// Pure Swift, zero-JSC lexical syntax highlighter covering 12+ languages.
/// Guarantees contiguous, non-overlapping `String.Index` ranges preserving 100% of input characters.
public enum NativeHighlighter {
    private struct LanguageSpec: Sendable {
        let keywords: Set<String>
        let types: Set<String>
        let lineComment: String?
        let blockCommentStart: String?
        let blockCommentEnd: String?
        let supportsSingleQuoteString: Bool
        let supportsBacktickString: Bool
        let caseInsensitiveKeywords: Bool
    }

    public static func highlight(_ code: String, language rawLanguage: String?) -> [HighlightToken] {
        highlight(code, language: HighlightLanguage.normalize(rawLanguage))
    }

    public static func highlight(_ code: String, language: HighlightLanguage) -> [HighlightToken] {
        guard !code.isEmpty else { return [] }

        switch language {
        case .plain:
            return [HighlightToken(kind: .plain, range: code.startIndex..<code.endIndex)]
        case .diff:
            return highlightDiff(code)
        case .json:
            return highlightJSON(code)
        case .yaml:
            return highlightYAML(code)
        case .html:
            return highlightHTML(code)
        case .css:
            return highlightCSS(code)
        default:
            return highlightCStyleOrScript(code, spec: spec(for: language))
        }
    }

    // MARK: - Language Specs

    private static func spec(for language: HighlightLanguage) -> LanguageSpec {
        switch language {
        case .swift:
            return LanguageSpec(
                keywords: [
                    "actor", "as", "async", "await", "break", "case", "catch", "class", "continue",
                    "default", "defer", "do", "else", "enum", "extension", "fallthrough", "false",
                    "fileprivate", "final", "for", "func", "guard", "if", "import", "in", "indirect",
                    "init", "inout", "internal", "is", "let", "mutating", "nil", "nonisolated",
                    "open", "override", "private", "protocol", "public", "repeat", "rethrows",
                    "return", "self", "Self", "some", "any", "static", "struct", "super", "switch",
                    "throw", "throws", "true", "try", "typealias", "var", "weak", "where", "while",
                ],
                types: [
                    "String", "Int", "Int64", "UInt", "UInt64", "Double", "Float", "Bool", "Data",
                    "Date", "URL", "UUID", "Error", "Sendable", "Codable", "Equatable", "Hashable",
                    "Task", "Array", "Dictionary", "Set", "Optional", "Result", "Void",
                ],
                lineComment: "//",
                blockCommentStart: "/*",
                blockCommentEnd: "*/",
                supportsSingleQuoteString: false,
                supportsBacktickString: false,
                caseInsensitiveKeywords: false
            )
        case .go:
            return LanguageSpec(
                keywords: [
                    "break", "case", "chan", "const", "continue", "default", "defer", "else",
                    "fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
                    "map", "package", "range", "return", "select", "struct", "switch", "type",
                    "var", "true", "false", "nil", "iota",
                ],
                types: [
                    "string", "int", "int8", "int16", "int32", "int64", "uint", "uint32", "uint64",
                    "float32", "float64", "bool", "byte", "rune", "error", "any", "context",
                ],
                lineComment: "//",
                blockCommentStart: "/*",
                blockCommentEnd: "*/",
                supportsSingleQuoteString: true,
                supportsBacktickString: true,
                caseInsensitiveKeywords: false
            )
        case .python:
            return LanguageSpec(
                keywords: [
                    "and", "as", "assert", "async", "await", "break", "class", "continue", "def",
                    "del", "elif", "else", "except", "False", "finally", "for", "from", "global",
                    "if", "import", "in", "is", "lambda", "None", "nonlocal", "not", "or", "pass",
                    "raise", "return", "True", "try", "while", "with", "yield", "match", "case",
                ],
                types: ["str", "int", "float", "bool", "list", "dict", "set", "tuple", "bytes", "Any", "Optional"],
                lineComment: "#",
                blockCommentStart: nil,
                blockCommentEnd: nil,
                supportsSingleQuoteString: true,
                supportsBacktickString: false,
                caseInsensitiveKeywords: false
            )
        case .typescript, .javascript:
            return LanguageSpec(
                keywords: [
                    "as", "async", "await", "break", "case", "catch", "class", "const", "continue",
                    "debugger", "default", "delete", "do", "else", "enum", "export", "extends",
                    "false", "finally", "for", "from", "function", "if", "implements", "import",
                    "in", "instanceof", "interface", "let", "new", "null", "of", "private",
                    "protected", "public", "readonly", "return", "static", "super", "switch",
                    "this", "throw", "true", "try", "type", "typeof", "undefined", "var", "void",
                    "while", "yield",
                ],
                types: ["string", "number", "boolean", "any", "unknown", "never", "Promise", "Record", "Array", "Map", "Set"],
                lineComment: "//",
                blockCommentStart: "/*",
                blockCommentEnd: "*/",
                supportsSingleQuoteString: true,
                supportsBacktickString: true,
                caseInsensitiveKeywords: false
            )
        case .sql:
            return LanguageSpec(
                keywords: [
                    "select", "from", "where", "insert", "into", "values", "update", "set", "delete",
                    "create", "table", "index", "alter", "drop", "join", "left", "right", "inner",
                    "outer", "on", "as", "and", "or", "not", "in", "is", "null", "order", "by",
                    "group", "having", "limit", "offset", "distinct", "union", "all", "case", "when",
                    "then", "else", "end", "begin", "commit", "rollback", "primary", "key", "foreign",
                    "references", "default", "constraint", "true", "false",
                ],
                types: ["int", "integer", "bigint", "text", "varchar", "boolean", "timestamp", "json", "jsonb", "uuid", "numeric"],
                lineComment: "--",
                blockCommentStart: "/*",
                blockCommentEnd: "*/",
                supportsSingleQuoteString: true,
                supportsBacktickString: false,
                caseInsensitiveKeywords: true
            )
        case .bash:
            return LanguageSpec(
                keywords: [
                    "if", "then", "else", "elif", "fi", "for", "in", "do", "done", "while", "until",
                    "case", "esac", "function", "return", "exit", "export", "local", "readonly",
                    "set", "unset", "shift", "source", "echo", "printf", "cd", "pwd", "true", "false",
                ],
                types: [],
                lineComment: "#",
                blockCommentStart: nil,
                blockCommentEnd: nil,
                supportsSingleQuoteString: true,
                supportsBacktickString: true,
                caseInsensitiveKeywords: false
            )
        case .rust:
            return LanguageSpec(
                keywords: [
                    "as", "async", "await", "break", "const", "continue", "crate", "dyn", "else",
                    "enum", "extern", "false", "fn", "for", "if", "impl", "in", "let", "loop",
                    "match", "mod", "move", "mut", "pub", "ref", "return", "self", "Self", "static",
                    "struct", "super", "trait", "true", "type", "unsafe", "use", "where", "while",
                ],
                types: ["String", "str", "i32", "i64", "u32", "u64", "usize", "f64", "bool", "Vec", "Option", "Result", "Box", "Arc"],
                lineComment: "//",
                blockCommentStart: "/*",
                blockCommentEnd: "*/",
                supportsSingleQuoteString: false,
                supportsBacktickString: false,
                caseInsensitiveKeywords: false
            )
        default:
            return LanguageSpec(
                keywords: [],
                types: [],
                lineComment: nil,
                blockCommentStart: nil,
                blockCommentEnd: nil,
                supportsSingleQuoteString: false,
                supportsBacktickString: false,
                caseInsensitiveKeywords: false
            )
        }
    }

    // MARK: - General Scanner

    private static func highlightCStyleOrScript(_ code: String, spec: LanguageSpec) -> [HighlightToken] {
        var tokens: [HighlightToken] = []
        var idx = code.startIndex

        func emit(_ kind: HighlightTokenKind, _ range: Range<String.Index>) {
            guard range.lowerBound < range.upperBound else { return }
            if let last = tokens.last, last.kind == kind && last.range.upperBound == range.lowerBound {
                tokens[tokens.count - 1] = HighlightToken(kind: kind, range: last.range.lowerBound..<range.upperBound)
            } else {
                tokens.append(HighlightToken(kind: kind, range: range))
            }
        }

        while idx < code.endIndex {
            // Line comment
            if let lc = spec.lineComment, code[idx...].hasPrefix(lc) {
                let start = idx
                if let nl = code[idx...].firstIndex(of: "\n") {
                    idx = nl
                } else {
                    idx = code.endIndex
                }
                emit(.comment, start..<idx)
                continue
            }

            // Block comment
            if let bcStart = spec.blockCommentStart, let bcEnd = spec.blockCommentEnd,
               code[idx...].hasPrefix(bcStart) {
                let start = idx
                let afterOpen = code.index(idx, offsetBy: bcStart.count)
                if let endRange = code.range(of: bcEnd, range: afterOpen..<code.endIndex) {
                    idx = endRange.upperBound
                } else {
                    idx = code.endIndex
                }
                emit(.comment, start..<idx)
                continue
            }

            let ch = code[idx]

            // String literals
            if ch == "\""
                || (ch == "'" && spec.supportsSingleQuoteString)
                || (ch == "`" && spec.supportsBacktickString) {
                let start = idx
                let end = scanQuotedString(in: code, from: idx, quote: ch)
                emit(.string, start..<end)
                idx = end
                continue
            }

            // Numbers
            if ch.isASCII && ch.isNumber {
                let start = idx
                var cur = code.index(after: idx)
                while cur < code.endIndex {
                    let c = code[cur]
                    if (c.isASCII && (c.isLetter || c.isNumber)) || c == "_" || c == "." {
                        cur = code.index(after: cur)
                    } else {
                        break
                    }
                }
                emit(.number, start..<cur)
                idx = cur
                continue
            }

            // Identifiers / Keywords / Types / Function calls
            if isIdentStart(ch) {
                let start = idx
                var cur = code.index(after: idx)
                while cur < code.endIndex && isIdentContinue(code[cur]) {
                    cur = code.index(after: cur)
                }
                let word = String(code[start..<cur])
                let lookup = spec.caseInsensitiveKeywords ? word.lowercased() : word

                let kind: HighlightTokenKind
                if spec.keywords.contains(lookup) {
                    kind = .keyword
                } else if spec.types.contains(lookup) || (word.first?.isUppercase == true && word.count > 1 && !spec.caseInsensitiveKeywords) {
                    kind = .type
                } else if cur < code.endIndex && code[cur] == "(" {
                    kind = .function
                } else {
                    kind = .plain
                }
                emit(kind, start..<cur)
                idx = cur
                continue
            }

            // Operators / Punctuation
            if "+-*/%=<>!&|^~?:".contains(ch) {
                let next = code.index(after: idx)
                emit(.operator, idx..<next)
                idx = next
                continue
            }
            if "()[]{},.;".contains(ch) {
                let next = code.index(after: idx)
                emit(.punctuation, idx..<next)
                idx = next
                continue
            }

            let next = code.index(after: idx)
            emit(.plain, idx..<next)
            idx = next
        }

        return tokens
    }

    // MARK: - Specialized Scanners

    private static func highlightJSON(_ code: String) -> [HighlightToken] {
        var tokens: [HighlightToken] = []
        var idx = code.startIndex

        func emit(_ kind: HighlightTokenKind, _ range: Range<String.Index>) {
            guard range.lowerBound < range.upperBound else { return }
            if let last = tokens.last, last.kind == kind && last.range.upperBound == range.lowerBound {
                tokens[tokens.count - 1] = HighlightToken(kind: kind, range: last.range.lowerBound..<range.upperBound)
            } else {
                tokens.append(HighlightToken(kind: kind, range: range))
            }
        }

        while idx < code.endIndex {
            let ch = code[idx]
            if ch == "\"" {
                let start = idx
                let end = scanQuotedString(in: code, from: idx, quote: "\"")
                // Look ahead skipping whitespace for `:` to distinguish JSON property key vs string value.
                var look = end
                while look < code.endIndex && (code[look] == " " || code[look] == "\t") {
                    look = code.index(after: look)
                }
                let isKey = look < code.endIndex && code[look] == ":"
                emit(isKey ? .property : .string, start..<end)
                idx = end
                continue
            }
            if ch == "-" || (ch.isASCII && ch.isNumber) {
                let start = idx
                var cur = code.index(after: idx)
                while cur < code.endIndex {
                    let c = code[cur]
                    if (c.isASCII && c.isNumber) || c == "." || c == "e" || c == "E" || c == "+" || c == "-" {
                        cur = code.index(after: cur)
                    } else {
                        break
                    }
                }
                emit(.number, start..<cur)
                idx = cur
                continue
            }
            if ch.isASCII && ch.isLetter {
                let start = idx
                var cur = code.index(after: idx)
                while cur < code.endIndex && code[cur].isASCII && code[cur].isLetter {
                    cur = code.index(after: cur)
                }
                let word = String(code[start..<cur])
                let kind: HighlightTokenKind = (word == "true" || word == "false" || word == "null") ? .keyword : .plain
                emit(kind, start..<cur)
                idx = cur
                continue
            }
            if "{}[],:".contains(ch) {
                let next = code.index(after: idx)
                emit(.punctuation, idx..<next)
                idx = next
                continue
            }
            let next = code.index(after: idx)
            emit(.plain, idx..<next)
            idx = next
        }
        return tokens
    }

    private static func highlightYAML(_ code: String) -> [HighlightToken] {
        var tokens: [HighlightToken] = []
        var lineStart = code.startIndex

        func emit(_ kind: HighlightTokenKind, _ range: Range<String.Index>) {
            guard range.lowerBound < range.upperBound else { return }
            tokens.append(HighlightToken(kind: kind, range: range))
        }

        while lineStart < code.endIndex {
            let lineEnd = code[lineStart...].firstIndex(of: "\n") ?? code.endIndex
            let line = code[lineStart..<lineEnd]
            let trimmed = line.drop(while: { $0 == " " || $0 == "\t" })

            if trimmed.hasPrefix("#") {
                emit(.comment, lineStart..<lineEnd)
            } else if let colon = line.firstIndex(of: ":") {
                emit(.property, lineStart..<colon)
                let afterColon = code.index(after: colon)
                emit(.punctuation, colon..<afterColon)
                if afterColon < lineEnd {
                    let val = line[afterColon..<lineEnd].trimmingCharacters(in: .whitespaces)
                    let kind: HighlightTokenKind
                    if val == "true" || val == "false" || val == "null" || val == "~" {
                        kind = .keyword
                    } else if Double(val) != nil {
                        kind = .number
                    } else if val.hasPrefix("\"") || val.hasPrefix("'") {
                        kind = .string
                    } else {
                        kind = .plain
                    }
                    emit(kind, afterColon..<lineEnd)
                }
            } else {
                emit(.plain, lineStart..<lineEnd)
            }

            if lineEnd < code.endIndex {
                let afterNL = code.index(after: lineEnd)
                emit(.plain, lineEnd..<afterNL)
                lineStart = afterNL
            } else {
                break
            }
        }
        return tokens
    }

    private static func highlightHTML(_ code: String) -> [HighlightToken] {
        var tokens: [HighlightToken] = []
        var idx = code.startIndex

        while idx < code.endIndex {
            if code[idx...].hasPrefix("<!--") {
                let start = idx
                let afterOpen = code.index(idx, offsetBy: 4)
                if let endRange = code.range(of: "-->", range: afterOpen..<code.endIndex) {
                    idx = endRange.upperBound
                } else {
                    idx = code.endIndex
                }
                tokens.append(HighlightToken(kind: .comment, range: start..<idx))
                continue
            }
            if code[idx] == "<" {
                let start = idx
                let tagClose = code[idx...].firstIndex(of: ">").map { code.index(after: $0) } ?? code.endIndex
                tokens.append(HighlightToken(kind: .keyword, range: start..<tagClose))
                idx = tagClose
                continue
            }
            let start = idx
            let nextTag = code[idx...].firstIndex(of: "<") ?? code.endIndex
            tokens.append(HighlightToken(kind: .plain, range: start..<nextTag))
            idx = nextTag
        }
        return tokens
    }

    private static func highlightCSS(_ code: String) -> [HighlightToken] {
        let cssSpec = LanguageSpec(
            keywords: ["@media", "@import", "@keyframes", "important", "none", "auto", "flex", "grid", "block", "solid"],
            types: [],
            lineComment: nil,
            blockCommentStart: "/*",
            blockCommentEnd: "*/",
            supportsSingleQuoteString: true,
            supportsBacktickString: false,
            caseInsensitiveKeywords: true
        )
        return highlightCStyleOrScript(code, spec: cssSpec)
    }

    private static func highlightDiff(_ code: String) -> [HighlightToken] {
        var tokens: [HighlightToken] = []
        var lineStart = code.startIndex

        while lineStart < code.endIndex {
            let lineEnd = code[lineStart...].firstIndex(of: "\n") ?? code.endIndex
            let nextStart = lineEnd < code.endIndex ? code.index(after: lineEnd) : code.endIndex
            let slice = code[lineStart..<lineEnd]

            let kind: HighlightTokenKind
            if slice.hasPrefix("@@") || slice.hasPrefix("diff ") || slice.hasPrefix("+++") || slice.hasPrefix("---") {
                kind = .diffHeader
            } else if slice.hasPrefix("+") {
                kind = .diffAdded
            } else if slice.hasPrefix("-") {
                kind = .diffRemoved
            } else {
                kind = .plain
            }
            tokens.append(HighlightToken(kind: kind, range: lineStart..<nextStart))
            lineStart = nextStart
        }
        return tokens
    }

    // MARK: - Character Helpers

    private static func scanQuotedString(in code: String, from start: String.Index, quote: Character) -> String.Index {
        var cur = code.index(after: start)
        while cur < code.endIndex {
            let c = code[cur]
            if c == "\\" {
                let escaped = code.index(after: cur)
                if escaped < code.endIndex {
                    cur = code.index(after: escaped)
                    continue
                }
            }
            if c == quote {
                return code.index(after: cur)
            }
            if c == "\n" && quote != "`" {
                return cur
            }
            cur = code.index(after: cur)
        }
        return code.endIndex
    }

    private static func isIdentStart(_ ch: Character) -> Bool {
        ch == "_" || ch == "@" || (ch.isASCII && ch.isLetter)
    }

    private static func isIdentContinue(_ ch: Character) -> Bool {
        ch == "_" || (ch.isASCII && (ch.isLetter || ch.isNumber))
    }
}
