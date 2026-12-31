import AppKit
import Foundation
import MarkdownParser
import MarkdownView

/// Unified Markdown parser entry point for FairyMac backed by `Lakr233/MarkdownView`
/// (`cmark-gfm` + LaTeX math placeholder repair).
public enum FairyMacMarkdownParser {
    /// Parses Markdown text into a `Sendable` `MarkdownParser.ParseResult`.
    /// Pass `isStreaming: true` to close unfinished tail delimiters via `MarkdownParser.StreamingTail`.
    public static func parse(_ markdown: String, isStreaming: Bool = false) -> MarkdownParser.ParseResult {
        MarkdownParser().parse(markdown, isStreaming: isStreaming)
    }

    /// Parses Markdown and repairs inline math placeholders that `cmark` misclassified as `.code` nodes.
    public static func repairedBlocks(from markdown: String, isStreaming: Bool = false) -> [MarkdownBlockNode] {
        parse(markdown, isStreaming: isStreaming).documentByRepairingInlineMathPlaceholders()
    }

    /// Repairs inline math placeholders in an arbitrary block tree against the provided `mathContext`.
    public static func repairInlineMathPlaceholders(
        in blocks: [MarkdownBlockNode],
        mathContext: [Int: String]
    ) -> [MarkdownBlockNode] {
        MarkdownParser.ParseResult.repairingInlineMathPlaceholders(in: blocks, mathContext: mathContext)
    }

    /// Builds a `MarkdownContent` instance with inline math placeholders repaired.
    @MainActor
    public static func makeContent(
        from markdown: String,
        theme: MarkdownTheme,
        isStreaming: Bool = false,
        locale: Locale = .autoupdatingCurrent
    ) -> MarkdownContent {
        let result = FairyMacMarkdownCache.shared.parseResult(for: markdown, isStreaming: isStreaming)
        return MarkdownContent(repairing: result, theme: theme, locale: locale)
    }
}

public extension MarkdownContent {
    /// Creates `MarkdownContent` after repairing inline math placeholders across the entire block tree.
    @MainActor
    convenience init(
        repairing result: MarkdownParser.ParseResult,
        theme: MarkdownTheme,
        locale: Locale = .autoupdatingCurrent
    ) {
        self.init(
            blocks: result.documentByRepairingInlineMathPlaceholders(),
            rendered: result.renderedContent(theme: theme),
            highlightMaps: result.highlightMaps(theme: theme),
            locale: locale
        )
    }
}

public extension MarkdownParser.ParseResult {
    /// Repairs inline math placeholders that `cmark` emitted as `.code` nodes inside nested or streamed blocks.
    func documentByRepairingInlineMathPlaceholders() -> [MarkdownBlockNode] {
        Self.repairingInlineMathPlaceholders(in: document, mathContext: mathContext)
    }

    static func repairingInlineMathPlaceholders(
        in blocks: [MarkdownBlockNode],
        mathContext: [Int: String]
    ) -> [MarkdownBlockNode] {
        blocks.map { repair(block: $0, mathContext: mathContext) }
    }

    private static func repairListItems(_ items: [RawListItem], mathContext: [Int: String]) -> [RawListItem] {
        items.map { RawListItem(children: $0.children.map { repair(block: $0, mathContext: mathContext) }) }
    }

    private static func repair(block: MarkdownBlockNode, mathContext: [Int: String]) -> MarkdownBlockNode {
        switch block {
        case let .blockquote(children):
            return .blockquote(children: children.map { repair(block: $0, mathContext: mathContext) })
        case let .bulletedList(isTight, items):
            return .bulletedList(isTight: isTight, items: repairListItems(items, mathContext: mathContext))
        case let .numberedList(isTight, start, items):
            return .numberedList(isTight: isTight, start: start, items: repairListItems(items, mathContext: mathContext))
        case let .taskList(isTight, items):
            return .taskList(
                isTight: isTight,
                items: items.map {
                    RawTaskListItem(
                        isCompleted: $0.isCompleted,
                        children: $0.children.map { repair(block: $0, mathContext: mathContext) }
                    )
                }
            )
        case let .paragraph(content):
            return .paragraph(content: repairAndSanitize(inlines: content, mathContext: mathContext))
        case let .heading(level, content):
            return .heading(level: level, content: repairAndSanitize(inlines: content, mathContext: mathContext))
        case let .table(columnAlignments, rows):
            return .table(
                columnAlignments: columnAlignments,
                rows: rows.map {
                    RawTableRow(
                        cells: $0.cells.map {
                            RawTableCell(content: repairAndSanitize(inlines: $0.content, mathContext: mathContext))
                        }
                    )
                }
            )
        case .codeBlock, .thematicBreak:
            return block
        }
    }

    private static func repairAndSanitize(
        inlines: [MarkdownInlineNode],
        mathContext: [Int: String]
    ) -> [MarkdownInlineNode] {
        inlines.flatMap { repair(inlineNode: $0, mathContext: mathContext) }
    }

    private static func repair(inlineNode: MarkdownInlineNode, mathContext: [Int: String]) -> [MarkdownInlineNode] {
        switch inlineNode {
        case let .code(content):
            guard MarkdownParser.typeForReplacementText(content) == .math,
                  let id = MarkdownParser.identifierForReplacementText(content),
                  let index = Int(id),
                  let latex = mathContext[index]
            else { return [inlineNode] }
            return [
                .math(
                    content: latex,
                    replacementIdentifier: MarkdownParser.replacementText(for: .math, identifier: id)
                )
            ]
        case let .emphasis(children):
            return [.emphasis(children: repairAndSanitize(inlines: children, mathContext: mathContext))]
        case let .strong(children):
            return [.strong(children: repairAndSanitize(inlines: children, mathContext: mathContext))]
        case let .strikethrough(children):
            return [.strikethrough(children: repairAndSanitize(inlines: children, mathContext: mathContext))]
        case let .link(destination, children):
            let safeChildren = repairAndSanitize(inlines: children, mathContext: mathContext)
            if FairyMacMarkdownLinkPolicy.validatedURL(from: destination) != nil {
                return [.link(destination: destination, children: safeChildren)]
            }
            // Strip disallowed link destinations at the AST layer so upstream AppKit Litext
            // context menus ("Open Link") can never invoke NSWorkspace.shared.open directly.
            return safeChildren
        case let .image(source, children):
            let safeChildren = repairAndSanitize(inlines: children, mathContext: mathContext)
            if FairyMacMarkdownLinkPolicy.validatedURL(from: source) != nil {
                return [.image(source: source, children: safeChildren)]
            }
            let altText = plainText(from: safeChildren)
            return [.text(altText.isEmpty ? source : altText)]
        default:
            return [inlineNode]
        }
    }

    private static func plainText(from inlines: [MarkdownInlineNode]) -> String {
        var out = ""
        for node in inlines {
            switch node {
            case let .text(str), let .code(str), let .html(str):
                out += str
            case let .math(latex, _):
                out += latex
            case .softBreak:
                out += " "
            case .lineBreak:
                out += "\n"
            case let .emphasis(children), let .strong(children), let .strikethrough(children),
                 let .link(_, children), let .image(_, children):
                out += plainText(from: children)
            }
        }
        return out
    }
}

/// Main-actor bounded LRU cache for settled `MarkdownParser.ParseResult` values.
/// Streaming parses (`isStreaming == true`) bypass the historical cache so long streamed replies
/// never evict settled messages. Cleared on logout, server switch, and local teardown.
@MainActor
public final class FairyMacMarkdownCache {
    public static let shared = FairyMacMarkdownCache(capacity: 256)

    public struct Key: Hashable, Sendable {
        public let markdown: String
        public let isStreaming: Bool

        public init(markdown: String, isStreaming: Bool) {
            self.markdown = markdown
            self.isStreaming = isStreaming
        }
    }

    private let capacity: Int
    private var storage: [Key: MarkdownParser.ParseResult] = [:]
    private var order: [Key] = []

    public private(set) var hits: Int = 0
    public private(set) var misses: Int = 0
    public var count: Int { storage.count }

    public init(capacity: Int = 256) {
        self.capacity = max(16, capacity)
    }

    public func parseResult(for markdown: String, isStreaming: Bool = false) -> MarkdownParser.ParseResult {
        if isStreaming {
            misses += 1
            return FairyMacMarkdownParser.parse(markdown, isStreaming: true)
        }
        let key = Key(markdown: markdown, isStreaming: false)
        if let existing = storage[key] {
            hits += 1
            promote(key)
            return existing
        }
        misses += 1
        let parsed = FairyMacMarkdownParser.parse(markdown, isStreaming: false)
        store(parsed, forKey: key)
        return parsed
    }

    public func cachedSettledResult(for markdown: String) -> MarkdownParser.ParseResult? {
        let key = Key(markdown: markdown, isStreaming: false)
        guard let existing = storage[key] else { return nil }
        hits += 1
        promote(key)
        return existing
    }

    public func storeSettled(_ result: MarkdownParser.ParseResult, for markdown: String) {
        let key = Key(markdown: markdown, isStreaming: false)
        store(result, forKey: key)
    }

    public func resetStats() {
        hits = 0
        misses = 0
    }

    public func clearAll() {
        storage.removeAll(keepingCapacity: false)
        order.removeAll(keepingCapacity: false)
        CodeHighlighter.current.renderCache.removeAll()
    }

    private func promote(_ key: Key) {
        if let idx = order.firstIndex(of: key) {
            order.remove(at: idx)
        }
        order.append(key)
    }

    private func store(_ value: MarkdownParser.ParseResult, forKey key: Key) {
        storage[key] = value
        promote(key)
        if order.count > capacity {
            let overflow = order.count - capacity
            for evicted in order.prefix(overflow) {
                storage.removeValue(forKey: evicted)
            }
            order.removeFirst(overflow)
        }
    }
}
