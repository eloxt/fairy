import FairyCore
import SwiftUI
import UIKit

/// Key identifying a single cached TextKit 2 prose leaf measurement.
public struct ProseLeafCacheKey: Hashable, Sendable {
    public let blockID: String
    public let contentHash: UInt64
    public let widthQuarterPt: Int
    public let isDark: Bool
    public let baseFontSizeTenthPt: Int
    public let roleTag: String

    public init(
        blockID: String,
        contentHash: UInt64,
        width: CGFloat,
        isDark: Bool,
        baseFontSize: CGFloat,
        roleTag: String
    ) {
        self.blockID = blockID
        self.contentHash = contentHash
        self.widthQuarterPt = max(1, Int((width * 4.0).rounded()))
        self.isDark = isDark
        self.baseFontSizeTenthPt = max(10, Int((baseFontSize * 10.0).rounded()))
        self.roleTag = roleTag
    }
}

/// Measured TextKit 2 prose leaf stored in `ProseLayoutCache`.
@MainActor
public final class ProseLeafEntry {
    public let attributedString: NSAttributedString
    public let contentStorage: NSTextContentStorage
    public let layoutManager: NSTextLayoutManager
    public let textContainer: NSTextContainer
    public let measuredSize: CGSize

    public init(attributedString: NSAttributedString, constrainedWidth: CGFloat) {
        self.attributedString = attributedString
        let storage = NSTextContentStorage()
        storage.attributedString = attributedString
        let manager = NSTextLayoutManager()
        let container = NSTextContainer(size: CGSize(width: max(1, constrainedWidth), height: .greatestFiniteMagnitude))
        container.lineFragmentPadding = 0
        manager.textContainer = container
        storage.addTextLayoutManager(manager)

        manager.ensureLayout(for: manager.documentRange)

        var maxWidth: CGFloat = 0
        var totalHeight: CGFloat = 0
        manager.enumerateTextLayoutFragments(
            from: manager.documentRange.location,
            options: [.ensuresLayout]
        ) { fragment in
            let frame = fragment.layoutFragmentFrame
            maxWidth = max(maxWidth, frame.maxX)
            totalHeight = max(totalHeight, frame.maxY)
            return true
        }

        self.contentStorage = storage
        self.layoutManager = manager
        self.textContainer = container
        self.measuredSize = CGSize(
            width: ceil(min(max(1, constrainedWidth), maxWidth)),
            height: ceil(max(1, totalHeight))
        )
    }
}

/// Main-actor LRU cache for TextKit 2 prose leaves.
/// Finalized prefix blocks hit this cache on every streaming delta without re-laying out text.
@MainActor
public final class ProseLayoutCache {
    public static let shared = ProseLayoutCache(capacity: 512)

    private let capacity: Int
    private var storage: [ProseLeafCacheKey: ProseLeafEntry] = [:]
    private var order: [ProseLeafCacheKey] = []

    public private(set) var hits: Int = 0
    public private(set) var misses: Int = 0
    nonisolated(unsafe) private var memoryWarningObserver: NSObjectProtocol?

    public init(capacity: Int = 512) {
        self.capacity = max(16, capacity)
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

    public func entry(
        for key: ProseLeafCacheKey,
        constrainedWidth: CGFloat,
        buildAttributed: () -> NSAttributedString
    ) -> ProseLeafEntry {
        if let existing = storage[key] {
            hits += 1
            touch(key)
            return existing
        }
        misses += 1
        let built = ProseLeafEntry(
            attributedString: buildAttributed(),
            constrainedWidth: constrainedWidth
        )
        insert(built, for: key)
        return built
    }

    public func resetStats() {
        hits = 0
        misses = 0
    }

    public func clearAll() {
        storage.removeAll()
        order.removeAll()
    }

    private func touch(_ key: ProseLeafCacheKey) {
        if let idx = order.firstIndex(of: key) {
            order.remove(at: idx)
            order.append(key)
        }
    }

    private func insert(_ entry: ProseLeafEntry, for key: ProseLeafCacheKey) {
        if storage[key] == nil, order.count >= capacity, let evicted = order.first {
            order.removeFirst()
            storage.removeValue(forKey: evicted)
        }
        storage[key] = entry
        if let idx = order.firstIndex(of: key) {
            order.remove(at: idx)
        }
        order.append(key)
    }
}

/// Converts `FairyCore.MarkdownInline` trees into attributed strings calibrated for Fairy's monochrome hierarchy.
public enum MarkdownInlineRenderer {
    public struct Style {
        public let baseFont: UIFont
        public let textColor: UIColor
        public let linkColor: UIColor
        public let inlineCodeColor: UIColor
        public let inlineCodeBackground: UIColor
        public let lineSpacing: CGFloat

        public init(
            baseFont: UIFont,
            textColor: UIColor,
            linkColor: UIColor = MonochromeTokens.inkPrimaryUI,
            inlineCodeColor: UIColor = MonochromeTokens.inkPrimaryUI,
            inlineCodeBackground: UIColor = MonochromeTokens.inlineCodeUI,
            lineSpacing: CGFloat = 4.0
        ) {
            self.baseFont = baseFont
            self.textColor = textColor
            self.linkColor = linkColor
            self.inlineCodeColor = inlineCodeColor
            self.inlineCodeBackground = inlineCodeBackground
            self.lineSpacing = lineSpacing
        }
    }

    public static func attributedString(
        from inlines: [MarkdownInline],
        style: Style
    ) -> NSAttributedString {
        let result = NSMutableAttributedString()
        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = style.lineSpacing
        paragraph.lineBreakMode = .byWordWrapping

        let baseAttributes: [NSAttributedString.Key: Any] = [
            .font: style.baseFont,
            .foregroundColor: style.textColor,
            .paragraphStyle: paragraph,
        ]
        append(inlines, into: result, attributes: baseAttributes, style: style)
        return result
    }

    public static func plainText(from inlines: [MarkdownInline]) -> String {
        var out = ""
        for inline in inlines {
            switch inline {
            case .text(let s):
                out += s
            case .strong(let inner), .emphasis(let inner), .strikethrough(let inner):
                out += plainText(from: inner)
            case .code(let code):
                out += code
            case .link(let label, _):
                out += plainText(from: label)
            case .softBreak:
                out += "\n"
            case .hardBreak:
                out += "\n"
            }
        }
        return out
    }

    private static func append(
        _ inlines: [MarkdownInline],
        into target: NSMutableAttributedString,
        attributes: [NSAttributedString.Key: Any],
        style: Style
    ) {
        for inline in inlines {
            switch inline {
            case .text(let text):
                target.append(NSAttributedString(string: text, attributes: attributes))

            case .strong(let children):
                var next = attributes
                if let current = attributes[.font] as? UIFont {
                    next[.font] = addingTraits(.traitBold, to: current)
                }
                append(children, into: target, attributes: next, style: style)

            case .emphasis(let children):
                var next = attributes
                if let current = attributes[.font] as? UIFont {
                    next[.font] = addingTraits(.traitItalic, to: current)
                }
                append(children, into: target, attributes: next, style: style)

            case .strikethrough(let children):
                var next = attributes
                next[.strikethroughStyle] = NSUnderlineStyle.single.rawValue
                append(children, into: target, attributes: next, style: style)

            case .code(let code):
                var next = attributes
                let size = max(12, style.baseFont.pointSize - 1.5)
                next[.font] = UIFont.monospacedSystemFont(ofSize: size, weight: .regular)
                next[.foregroundColor] = style.inlineCodeColor
                next[.backgroundColor] = style.inlineCodeBackground
                target.append(NSAttributedString(string: " \(code) ", attributes: next))

            case .link(let label, let destination):
                var next = attributes
                if MarkdownBlockParser.isSafeLinkDestination(destination), let url = URL(string: destination) {
                    next[.link] = url
                    next[.foregroundColor] = style.linkColor
                    next[.underlineStyle] = NSUnderlineStyle.single.rawValue
                }
                append(label, into: target, attributes: next, style: style)

            case .softBreak, .hardBreak:
                target.append(NSAttributedString(string: "\n", attributes: attributes))
            }
        }
    }

    private static func addingTraits(_ trait: UIFontDescriptor.SymbolicTraits, to font: UIFont) -> UIFont {
        let combined = font.fontDescriptor.symbolicTraits.union(trait)
        guard let desc = font.fontDescriptor.withSymbolicTraits(combined) else {
            return font
        }
        return UIFont(descriptor: desc, size: font.pointSize)
    }
}

/// TextKit 2 leaf renderer backed by `ProseLayoutCache`.
/// Draws directly with `NSTextLayoutManager` for zero scroll-view nesting overhead and crisp link tap support.
public struct TextKit2ProseLeafView: View {
    public let blockID: String
    public let contentHash: UInt64
    public let inlines: [MarkdownInline]
    public let baseFont: UIFont
    public let textColor: UIColor
    public let lineSpacing: CGFloat
    public let roleTag: String
    public let maxWidth: CGFloat
    public let cache: ProseLayoutCache

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.openURL) private var openURL

    public init(
        blockID: String,
        contentHash: UInt64,
        inlines: [MarkdownInline],
        baseFont: UIFont = UIFont.preferredFont(forTextStyle: .body),
        textColor: UIColor = MonochromeTokens.inkPrimaryUI,
        lineSpacing: CGFloat = 4.0,
        roleTag: String = "body",
        maxWidth: CGFloat,
        cache: ProseLayoutCache = .shared
    ) {
        self.blockID = blockID
        self.contentHash = contentHash
        self.inlines = inlines
        self.baseFont = baseFont
        self.textColor = textColor
        self.lineSpacing = lineSpacing
        self.roleTag = roleTag
        self.maxWidth = max(40, maxWidth)
        self.cache = cache
    }

    public var body: some View {
        let isDark = colorScheme == .dark
        let key = ProseLeafCacheKey(
            blockID: blockID,
            contentHash: contentHash,
            width: maxWidth,
            isDark: isDark,
            baseFontSize: baseFont.pointSize,
            roleTag: roleTag
        )
        let entry = cache.entry(for: key, constrainedWidth: maxWidth) {
            let resolvedText = textColor.resolvedColor(
                with: UITraitCollection(userInterfaceStyle: isDark ? .dark : .light)
            )
            let resolvedInlineBg = MonochromeTokens.inlineCodeUI.resolvedColor(
                with: UITraitCollection(userInterfaceStyle: isDark ? .dark : .light)
            )
            let style = MarkdownInlineRenderer.Style(
                baseFont: baseFont,
                textColor: resolvedText,
                linkColor: resolvedText,
                inlineCodeColor: resolvedText,
                inlineCodeBackground: resolvedInlineBg,
                lineSpacing: lineSpacing
            )
            return MarkdownInlineRenderer.attributedString(from: inlines, style: style)
        }

        TextKit2DrawingRepresentable(entry: entry) { url in
            openURL(url)
        }
        .frame(width: entry.measuredSize.width, height: entry.measuredSize.height, alignment: .topLeading)
        .accessibilityLabel(MarkdownInlineRenderer.plainText(from: inlines))
    }
}

private struct TextKit2DrawingRepresentable: UIViewRepresentable {
    let entry: ProseLeafEntry
    let onOpenURL: (URL) -> Void

    func makeUIView(context: Context) -> TextKit2LeafUIView {
        let view = TextKit2LeafUIView()
        view.backgroundColor = .clear
        view.isOpaque = false
        view.entry = entry
        view.onOpenURL = onOpenURL
        return view
    }

    func updateUIView(_ uiView: TextKit2LeafUIView, context: Context) {
        uiView.onOpenURL = onOpenURL
        if uiView.entry !== entry {
            uiView.entry = entry
            uiView.setNeedsDisplay()
        }
    }
}

private final class TextKit2LeafUIView: UIView {
    var entry: ProseLeafEntry?
    var onOpenURL: ((URL) -> Void)?

    override init(frame: CGRect) {
        super.init(frame: frame)
        let tap = UITapGestureRecognizer(target: self, action: #selector(handleTap(_:)))
        addGestureRecognizer(tap)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func draw(_ rect: CGRect) {
        guard let entry, let ctx = UIGraphicsGetCurrentContext() else { return }
        ctx.saveGState()
        entry.layoutManager.enumerateTextLayoutFragments(
            from: entry.layoutManager.documentRange.location,
            options: [.ensuresLayout]
        ) { fragment in
            let origin = fragment.layoutFragmentFrame.origin
            fragment.draw(at: origin, in: ctx)
            return true
        }
        ctx.restoreGState()
    }

    @objc private func handleTap(_ recognizer: UITapGestureRecognizer) {
        guard let entry else { return }
        let point = recognizer.location(in: self)
        guard let fragment = entry.layoutManager.textLayoutFragment(for: point) else { return }
        let localPoint = CGPoint(
            x: point.x - fragment.layoutFragmentFrame.origin.x,
            y: point.y - fragment.layoutFragmentFrame.origin.y
        )
        for lineFragment in fragment.textLineFragments {
            if lineFragment.typographicBounds.contains(localPoint) {
                let charIdx = lineFragment.characterIndex(for: localPoint)
                let docStart = entry.contentStorage.offset(
                    from: entry.contentStorage.documentRange.location,
                    to: fragment.rangeInElement.location
                )
                let absoluteIndex = docStart + charIdx
                if absoluteIndex >= 0,
                   absoluteIndex < entry.attributedString.length,
                   let url = entry.attributedString.attribute(.link, at: absoluteIndex, effectiveRange: nil) as? URL {
                    onOpenURL?(url)
                }
                return
            }
        }
    }
}
