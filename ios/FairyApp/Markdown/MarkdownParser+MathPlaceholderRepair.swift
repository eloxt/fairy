import Foundation
import LRUCache
import MarkdownParser
import MarkdownView
import UIKit

/// Unified Markdown parser entry point for Fairy iOS backed by `Lakr233/MarkdownView` (`cmark-gfm` + LaTeX).
public enum FairyMarkdownParser {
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
        let result = FairyMarkdownCache.shared.parseResult(for: markdown, isStreaming: isStreaming)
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
            return .paragraph(content: content.map { repair(inlineNode: $0, mathContext: mathContext) })
        case let .heading(level, content):
            return .heading(level: level, content: content.map { repair(inlineNode: $0, mathContext: mathContext) })
        case let .table(columnAlignments, rows):
            return .table(
                columnAlignments: columnAlignments,
                rows: rows.map {
                    RawTableRow(
                        cells: $0.cells.map {
                            RawTableCell(content: $0.content.map { repair(inlineNode: $0, mathContext: mathContext) })
                        }
                    )
                }
            )
        case .codeBlock, .thematicBreak:
            return block
        }
    }

    private static func repair(inlineNode: MarkdownInlineNode, mathContext: [Int: String]) -> MarkdownInlineNode {
        switch inlineNode {
        case let .code(content):
            guard MarkdownParser.typeForReplacementText(content) == .math,
                  let id = MarkdownParser.identifierForReplacementText(content),
                  let index = Int(id),
                  let latex = mathContext[index]
            else { return inlineNode }
            return .math(
                content: latex,
                replacementIdentifier: MarkdownParser.replacementText(for: .math, identifier: id)
            )
        case let .emphasis(children):
            return .emphasis(children: children.map { repair(inlineNode: $0, mathContext: mathContext) })
        case let .strong(children):
            return .strong(children: children.map { repair(inlineNode: $0, mathContext: mathContext) })
        case let .strikethrough(children):
            return .strikethrough(children: children.map { repair(inlineNode: $0, mathContext: mathContext) })
        case let .link(destination, children):
            return .link(destination: destination, children: children.map { repair(inlineNode: $0, mathContext: mathContext) })
        case let .image(source, children):
            return .image(source: source, children: children.map { repair(inlineNode: $0, mathContext: mathContext) })
        default:
            return inlineNode
        }
    }
}

/// Main-actor `LRUCache`-backed cache for historical `MarkdownParser.ParseResult` values.
/// Streaming parses (`isStreaming == true`) bypass the historical cache so long streamed replies
/// never evict settled messages. Cleared on memory pressure, logout, and local-cache purge.
@MainActor
public final class FairyMarkdownCache {
    public static let shared = FairyMarkdownCache(capacity: 256)

    public struct Key: Hashable, Sendable {
        public let markdown: String
        public let isStreaming: Bool

        public init(markdown: String, isStreaming: Bool) {
            self.markdown = markdown
            self.isStreaming = isStreaming
        }
    }

    private let cache: LRUCache<Key, MarkdownParser.ParseResult>

    public private(set) var hits: Int = 0
    public private(set) var misses: Int = 0
    public var count: Int { cache.count }

    private nonisolated(unsafe) var memoryWarningObserver: NSObjectProtocol?

    public init(capacity: Int = 256) {
        self.cache = LRUCache<Key, MarkdownParser.ParseResult>(
            countLimit: max(16, capacity),
            clearsOnMemoryPressure: true
        )
        memoryWarningObserver = NotificationCenter.default.addObserver(
            forName: UIApplication.didReceiveMemoryWarningNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in
                self?.clearAll()
            }
        }
    }

    deinit {
        if let observer = memoryWarningObserver {
            NotificationCenter.default.removeObserver(observer)
        }
    }

    public func parseResult(for markdown: String, isStreaming: Bool = false) -> MarkdownParser.ParseResult {
        if isStreaming {
            misses += 1
            return FairyMarkdownParser.parse(markdown, isStreaming: true)
        }
        let key = Key(markdown: markdown, isStreaming: false)
        if let existing = cache.value(forKey: key) {
            hits += 1
            return existing
        }
        misses += 1
        let parsed = FairyMarkdownParser.parse(markdown, isStreaming: false)
        cache.setValue(parsed, forKey: key)
        return parsed
    }

    public func resetStats() {
        hits = 0
        misses = 0
    }

    public func clearAll() {
        cache.removeAll()
        CodeHighlighter.current.renderCache.removeAll()
    }
}
