import AppKit
import CoreText
import FairyCore
import Foundation
import Litext
import LitextAnimation
import MarkdownParser
import MarkdownView
import XCTest
@testable import Fairy

final class V41MarkdownViewMacTests: XCTestCase {
    // MARK: - Helpers

    @MainActor
    private func makeSession(language: FairyLanguagePreference = .en) -> (AppSessionController, UserDefaults, String) {
        let suite = "com.eloxt.fairy.v41.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        let l10n = LanguageCoordinator(defaults: defaults)
        l10n.setPreference(language)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            serverURL: "http://127.0.0.1:8080",
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        return (session, defaults, suite)
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    @MainActor
    private func settleAsyncUI(_ milliseconds: UInt64 = 250) async {
        try? await Task.sleep(nanoseconds: milliseconds * 1_000_000)
        await Task.yield()
    }

    private func collectInlineNodes(from blocks: [MarkdownBlockNode]) -> [MarkdownInlineNode] {
        var out: [MarkdownInlineNode] = []
        func walkInline(_ node: MarkdownInlineNode) {
            out.append(node)
            switch node {
            case let .emphasis(children), let .strong(children), let .strikethrough(children),
                 let .link(_, children), let .image(_, children):
                children.forEach(walkInline)
            case .text, .softBreak, .lineBreak, .code, .html, .math:
                break
            }
        }
        func walkBlock(_ block: MarkdownBlockNode) {
            switch block {
            case let .paragraph(inlines), let .heading(_, inlines):
                inlines.forEach(walkInline)
            case let .blockquote(children):
                children.forEach(walkBlock)
            case let .bulletedList(_, items), let .numberedList(_, _, items):
                items.forEach { $0.children.forEach(walkBlock) }
            case let .taskList(_, items):
                items.forEach { $0.children.forEach(walkBlock) }
            case let .table(_, rows):
                for row in rows {
                    for cell in row.cells {
                        cell.content.forEach(walkInline)
                    }
                }
            case .codeBlock, .thematicBreak:
                break
            }
        }
        blocks.forEach(walkBlock)
        return out
    }

    private func srgbComponents(of color: NSColor, dark: Bool) -> (r: CGFloat, g: CGFloat, b: CGFloat, a: CGFloat) {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        var result: (CGFloat, CGFloat, CGFloat, CGFloat) = (0, 0, 0, 0)
        appearance.performAsCurrentDrawingAppearance {
            if let srgb = color.usingColorSpace(.sRGB) {
                result = (srgb.redComponent, srgb.greenComponent, srgb.blueComponent, srgb.alphaComponent)
            }
        }
        return result
    }

    // MARK: - 1. LaTeX Math Parsing & Placeholder Repair

    @MainActor
    func test01_LaTeXMathParsingAndPlaceholderRepair() {
        let markdown = """
        Inline energy equation $E=mc^2$ and nested list:

        - Derivative $\\frac{d}{dx} e^x = e^x$
        > Quote with $\\alpha + \\beta = \\gamma$

        $$
        \\int_0^\\infty e^{-x^2}\\,dx = \\frac{\\sqrt{\\pi}}{2}
        $$

        | Formula | Meaning |
        | --- | --- |
        | $a^2 + b^2 = c^2$ | Pythagorean |
        """

        let parsed = FairyMacMarkdownParser.parse(markdown, isStreaming: false)
        XCTAssertGreaterThanOrEqual(parsed.mathContext.count, 4, "Expected inline, list, quote, display, and table math contexts")

        let repaired = parsed.documentByRepairingInlineMathPlaceholders()
        let allInlines = collectInlineNodes(from: repaired)
        let mathNodes = allInlines.compactMap { node -> String? in
            if case let .math(content, _) = node { return content }
            return nil
        }
        XCTAssertGreaterThanOrEqual(mathNodes.count, 4)

        // Synthetic misclassified `.code` placeholder must repair to `.math` across paragraphs, lists, quotes, headings, and tables.
        let placeholder = MarkdownParser.replacementText(for: .math, identifier: "42")
        let synthetic: [MarkdownBlockNode] = [
            .paragraph(content: [.code(placeholder), .code("normalCode()")]),
            .heading(level: 2, content: [.emphasis(children: [.code(placeholder)])]),
            .blockquote(children: [.paragraph(content: [.strong(children: [.code(placeholder)])])]),
            .table(
                columnAlignments: [.left],
                rows: [RawTableRow(cells: [RawTableCell(content: [.code(placeholder)])])]
            ),
        ]
        let fixed = FairyMacMarkdownParser.repairInlineMathPlaceholders(
            in: synthetic,
            mathContext: [42: "\\sum_{i=1}^n i = \\frac{n(n+1)}{2}"]
        )
        let fixedInlines = collectInlineNodes(from: fixed)
        let repairedMathCount = fixedInlines.filter {
            if case let .math(latex, _) = $0 {
                return latex.contains("\\sum_{i=1}^n")
            }
            return false
        }.count
        XCTAssertEqual(repairedMathCount, 4, "All 4 misclassified math placeholders must repair to .math nodes")

        let preservedCodeCount = fixedInlines.filter {
            if case let .code(text) = $0 { return text == "normalCode()" }
            return false
        }.count
        XCTAssertEqual(preservedCodeCount, 1, "Legitimate inline code must remain .code")

        // Verify SwiftMath produces concrete rendered template images.
        let content = MarkdownContent(repairing: parsed, theme: FairyMacMarkdownTheme.default)
        XCTAssertFalse(content.rendered.isEmpty)
        for (_, item) in content.rendered {
            XCTAssertNotNil(item.image, "SwiftMath must render image for \(item.text)")
            XCTAssertEqual(item.image?.isTemplate, true)
        }
    }

    // MARK: - 2. FairyMacMarkdownTheme 1:1 Exact Token & Zero Cobalt Blue Audit

    @MainActor
    func test02_FairyMacMarkdownThemeTokensExactAlignmentAndZeroSystemBlue() {
        let theme = FairyMacMarkdownTheme.default

        // Typography sizes
        XCTAssertEqual(theme.fonts.body.pointSize, 13.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.bold.pointSize, 13.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.italic.pointSize, 13.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.title.pointSize, 16.0, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.largeTitle.pointSize, 18.0, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.codeInline.pointSize, 12.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.code.pointSize, 12.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.footnote.pointSize, 11.5, accuracy: 0.01)
        XCTAssertTrue(theme.fonts.codeInline.fontDescriptor.symbolicTraits.contains(.monoSpace))
        XCTAssertTrue(theme.fonts.code.fontDescriptor.symbolicTraits.contains(.monoSpace))

        // Spacings & sizes
        XCTAssertEqual(theme.spacings.final, 0, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.paragraph, 10, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.headingBefore, 12, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.general, 8, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.list, 6, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.cell, 24, accuracy: 0.01)
        XCTAssertEqual(theme.sizes.bullet, 4, accuracy: 0.01)

        // Core ink & surface hex checks
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.body, dark: false), "#171717")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.body, dark: true), "#F2F2F2")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.highlight, dark: false), "#171717")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.highlight, dark: true), "#F2F2F2")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.code, dark: false), "#171717")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.code, dark: true), "#F2F2F2")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.codeBlockBackground, dark: false), "#FAFAFC")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.codeBlockBackground, dark: true), "#1B1B1E")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.codeBlockBarBackground, dark: false), "#F0F0F3")
        XCTAssertEqual(FairyTheme.hexString(of: theme.colors.codeBlockBarBackground, dark: true), "#252529")

        // Selection & link highlight MUST be explicit monochrome (never nil, never cobalt blue)
        guard let selection = theme.colors.selectionBackground else {
            return XCTFail("theme.colors.selectionBackground must never be nil")
        }
        let lightSel = srgbComponents(of: selection, dark: false)
        let darkSel = srgbComponents(of: selection, dark: true)
        XCTAssertEqual(lightSel.r, lightSel.g, accuracy: 0.01)
        XCTAssertEqual(lightSel.g, lightSel.b, accuracy: 0.01)
        XCTAssertEqual(lightSel.a, 0.15, accuracy: 0.01)
        XCTAssertEqual(darkSel.r, darkSel.g, accuracy: 0.01)
        XCTAssertEqual(darkSel.g, darkSel.b, accuracy: 0.01)
        XCTAssertEqual(darkSel.a, 0.20, accuracy: 0.01)

        let lightLinkHL = srgbComponents(of: FairyMacMarkdownTheme.linkHighlightBackgroundNS, dark: false)
        let darkLinkHL = srgbComponents(of: FairyMacMarkdownTheme.linkHighlightBackgroundNS, dark: true)
        XCTAssertEqual(lightLinkHL.r, lightLinkHL.b, accuracy: 0.01)
        XCTAssertEqual(lightLinkHL.a, 0.10, accuracy: 0.01)
        XCTAssertEqual(darkLinkHL.r, darkLinkHL.b, accuracy: 0.01)
        XCTAssertEqual(darkLinkHL.a, 0.14, accuracy: 0.01)

        // Table tokens
        XCTAssertEqual(theme.table.cornerRadius, 10, accuracy: 0.01)
        XCTAssertEqual(theme.table.borderWidth, 0.5, accuracy: 0.01)
        XCTAssertEqual(FairyTheme.hexString(of: theme.table.headerBackgroundColor, dark: false), "#F0F0F3")
        XCTAssertEqual(FairyTheme.hexString(of: theme.table.headerBackgroundColor, dark: true), "#27272B")
        XCTAssertEqual(FairyTheme.hexString(of: theme.table.cellBackgroundColor, dark: false), "#FFFFFF")
        XCTAssertEqual(FairyTheme.hexString(of: theme.table.cellBackgroundColor, dark: true), "#1B1B1E")

        // All 8 syntax tokens Light / Dark exact hex
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.comment, dark: false), "#86868B")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.comment, dark: true), "#7A7A80")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.keyword, dark: false), "#7E3AA0")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.keyword, dark: true), "#C892E8")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.string, dark: false), "#16804A")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.string, dark: true), "#52C994")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.number, dark: false), "#B8640B")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.number, dark: true), "#EBB354")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.type, dark: false), "#355378")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.type, dark: true), "#95B4D8")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.attribute, dark: false), "#525257")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.attribute, dark: true), "#AEAEB2")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.meta, dark: false), "#8A6D1B")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.meta, dark: true), "#D4B55D")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.variable, dark: false), "#A84448")
        XCTAssertEqual(FairyTheme.hexString(of: theme.syntax.variable, dark: true), "#E08C8F")
    }

    // MARK: - 3. Inline Typography, Monospace/Heading Italic Protection, Table & TableSheetWindow

    @MainActor
    func test03_InlineTypographyMonospaceHeadingItalicProtectionAndTableSheetStyling() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let markdown = """
        ## *Emphasized Heading* and `inlineCode`

        Paragraph with *true italic*, *`italicMono`*, **bold**, ~~strike~~, and [Fairy Docs](https://fairy.eloxt.cn).

        | Component | Emphasis & Link |
        | --- | --- |
        | Renderer | *italic cell* with [Spec](https://fairy.eloxt.cn/spec) and *`monoCell`* |
        """

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 920, height: 680),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .aqua)

        let bubble = AssistantBubbleRowView(session: session)
        bubble.configure(messageID: "msg-typo", markdown: markdown, isStreaming: false, maxWidth: 520, onAsyncRelayout: {})
        bubble.frame = NSRect(origin: .zero, size: bubble.measuredSize)
        window.contentView = bubble
        window.contentView?.layoutSubtreeIfNeeded()

        let streamView = bubble.markdownStreamViewForTesting
        XCTAssertTrue(streamView.textLabelView.isSelectable, "Cross-paragraph continuous selection must be enabled")
        XCTAssertEqual(streamView.textLabelView.linkHighlightColor, FairyMacMarkdownTheme.linkHighlightBackgroundNS)
        XCTAssertEqual(streamView.textLabelView.selectionBackgroundColor, FairyMacMarkdownTheme.selectionBackgroundNS)

        let doc = streamView.textLabelView.attributedText
        let full = NSRange(location: 0, length: doc.length)

        // Zero thick-underline emphasis remains in prose.
        doc.enumerateAttribute(.underlineStyle, in: full, options: []) { value, _, _ in
            if let style = value as? Int {
                XCTAssertNotEqual(style, NSUnderlineStyle.thick.rawValue, "Thick underline emphasis must be replaced by true italic")
            }
        }

        // Heading emphasis preserves 16pt heading size.
        let headingRange = (doc.string as NSString).range(of: "Emphasized Heading")
        XCTAssertNotEqual(headingRange.location, NSNotFound)
        if let headingFont = doc.attribute(.font, at: headingRange.location, effectiveRange: nil) as? NSFont {
            XCTAssertEqual(headingFont.pointSize, 16.0, accuracy: 0.1, "Heading emphasis must preserve 16pt title size")
        } else {
            XCTFail("Expected NSFont on Emphasized Heading")
        }

        // Monospace emphasis preserves monospace family and 12.5pt size.
        let monoRange = (doc.string as NSString).range(of: "italicMono")
        XCTAssertNotEqual(monoRange.location, NSNotFound)
        if let monoFont = doc.attribute(.font, at: monoRange.location, effectiveRange: nil) as? NSFont {
            XCTAssertEqual(monoFont.pointSize, 12.5, accuracy: 0.1, "Monospace emphasis must preserve 12.5pt size")
            let isMono = monoFont.fontDescriptor.symbolicTraits.contains(.monoSpace)
                || monoFont.fontName.lowercased().contains("mono")
                || monoFont.familyName?.lowercased().contains("mono") == true
            XCTAssertTrue(isMono, "Monospace emphasis must remain monospaced (got \(monoFont.fontName))")
        } else {
            XCTFail("Expected NSFont on italicMono")
        }

        // Link carries single inkMuted underline.
        let linkRange = (doc.string as NSString).range(of: "Fairy Docs")
        XCTAssertNotEqual(linkRange.location, NSNotFound)
        XCTAssertEqual(doc.attribute(.underlineStyle, at: linkRange.location, effectiveRange: nil) as? Int, NSUnderlineStyle.single.rawValue)
        XCTAssertEqual(doc.attribute(.underlineColor, at: linkRange.location, effectiveRange: nil) as? NSColor, FairyMacMarkdownTheme.linkUnderlineNS)

        // Embedded TableView cells carry monochrome highlight/selection, single-underlined links, and zero thick underlines.
        let cellLabels = streamView.embeddedTableCellLabelsForTesting
        XCTAssertGreaterThanOrEqual(cellLabels.count, 4)
        var foundCellLink = false
        for label in cellLabels {
            XCTAssertEqual(label.linkHighlightColor, FairyMacMarkdownTheme.linkHighlightBackgroundNS)
            XCTAssertEqual(label.selectionBackgroundColor, FairyMacMarkdownTheme.selectionBackgroundNS)
            let cellAttr = label.attributedText
            let cellFull = NSRange(location: 0, length: cellAttr.length)
            cellAttr.enumerateAttributes(in: cellFull, options: []) { attrs, _, _ in
                if let style = attrs[.underlineStyle] as? Int {
                    XCTAssertNotEqual(style, NSUnderlineStyle.thick.rawValue, "Table cell must not use thick underline for emphasis")
                }
                if attrs[.link] != nil {
                    foundCellLink = true
                    XCTAssertEqual(attrs[.underlineStyle] as? Int, NSUnderlineStyle.single.rawValue)
                    XCTAssertEqual(attrs[.underlineColor] as? NSColor, FairyMacMarkdownTheme.linkUnderlineNS)
                }
            }
        }
        XCTAssertTrue(foundCellLink, "Expected styled link inside embedded TableView cell")

        // Expanded TableSheetWindow inherits monochrome styling & enforces double-sheet guard.
        guard let sheet = bubble.presentFirstTableExpandSheet() else {
            return XCTFail("Expected TableSheetWindow to open")
        }
        pumpRunLoop(0.08)
        XCTAssertTrue(String(describing: type(of: sheet)).contains("TableSheetWindow"))
        XCTAssertNil(bubble.presentFirstTableExpandSheet(), "Double-sheet guard must reject second sheet while attachedSheet != nil")

        var sheetLabels: [TextLabelView] = []
        func walk(_ view: NSView) {
            if let lbl = view as? TextLabelView { sheetLabels.append(lbl); return }
            view.subviews.forEach(walk)
        }
        if let root = sheet.contentView { walk(root) }
        XCTAssertGreaterThanOrEqual(sheetLabels.count, 4)
        for lbl in sheetLabels {
            XCTAssertEqual(lbl.linkHighlightColor, FairyMacMarkdownTheme.linkHighlightBackgroundNS)
            XCTAssertEqual(lbl.selectionBackgroundColor, FairyMacMarkdownTheme.selectionBackgroundNS)
        }

        window.endSheet(sheet)
        pumpRunLoop(0.15)
        window.close()
    }

    // MARK: - 4. Safe Link Policy Whitelist

    @MainActor
    func test04_SafeLinkPolicyAllowsSafeSchemesAndBlocksDangerousSchemes() {
        let allowed = [
            "https://fairy.eloxt.cn/docs?q=1",
            "http://localhost:8080/health",
            "mailto:support@eloxt.cn",
            "tel:+14155550199",
            "fairy://thread/abc123",
        ]
        for raw in allowed {
            XCTAssertNotNil(FairyMacMarkdownLinkPolicy.validatedURL(from: raw), "Expected safe URL allowed: \(raw)")
        }

        let blocked = [
            "javascript:alert(1)",
            "file:///etc/passwd",
            "data:text/html,<script>alert(1)</script>",
            "vbscript:msgbox(1)",
            "applescript://com.apple.scripteditor",
            "ssh://root@127.0.0.1",
            "smb://192.168.1.1/share",
            "ftp://example.com/file",
            "about:blank",
            "https://",
            "",
            "   ",
        ]
        for raw in blocked {
            XCTAssertNil(FairyMacMarkdownLinkPolicy.validatedURL(from: raw), "Expected dangerous/malformed URL blocked: \(raw)")
        }

        // Verify FairyMacMarkdownStreamView linkHandler routes strictly through FairyMacMarkdownLinkPolicy.
        let streamView = FairyMacMarkdownStreamView()
        var openedURLs: [URL] = []
        streamView.onOpenSafeURL = { openedURLs.append($0) }
        streamView.linkHandler?(.string("javascript:alert(1)"), NSRange(location: 0, length: 4), .zero)
        streamView.linkHandler?(.string("file:///Users/zane/.ssh/id_rsa"), NSRange(location: 0, length: 4), .zero)
        streamView.linkHandler?(.string("https://fairy.eloxt.cn"), NSRange(location: 0, length: 4), .zero)
        XCTAssertEqual(openedURLs.map(\.absoluteString), ["https://fairy.eloxt.cn"])
    }

    // MARK: - 5. Streaming, Cell Reuse Safety, End-of-Stream Guard & Reduce Motion

    @MainActor
    func test05_StreamingReuseSafetyEndOfStreamGuardAndReduceMotion() {
        let streamView = FairyMacMarkdownStreamView()
        var reduceMotion = false
        streamView.reduceMotionProvider = { reduceMotion }

        // 1. Streaming unclosed Markdown delimiters parse cleanly without crashing.
        let partialStream = "## Streaming Heading\n\n**Unclosed bold and $E=mc^2\n\n```swift\nlet x = 1"
        streamView.configure(markdown: partialStream, messageID: "msg-stream-1", isStreaming: true)
        XCTAssertTrue(streamView.isStreaming)
        XCTAssertNotNil(streamView.animator)
        XCTAssertGreaterThan(streamView.contextViewFadeDuration, 0)

        // Enqueue a streamed update, then immediately recycle the view for a different settled messageID.
        streamView.configure(markdown: partialStream + "\nlet y = 2", messageID: "msg-stream-1", isStreaming: true)
        streamView.configure(markdown: "Brand new settled message B", messageID: "msg-settled-2", isStreaming: false)
        pumpRunLoop(0.15)
        XCTAssertFalse(streamView.isStreaming)
        XCTAssertTrue(streamView.textLabelView.attributedText.string.contains("Brand new settled message B"))
        XCTAssertFalse(streamView.textLabelView.attributedText.string.contains("Streaming Heading"), "Recycled view must never flush stale coalesced message")

        // 2. End-of-stream fade-in guard: streaming -> settled on same messageID with final chunk keeps fade-in alive.
        streamView.configure(markdown: "Chunk 1 ", messageID: "msg-stream-3", isStreaming: true)
        XCTAssertTrue(streamView.isStreaming)
        streamView.configure(markdown: "Chunk 1 and final chunk 2.", messageID: "msg-stream-3", isStreaming: false)
        XCTAssertTrue(streamView.finishesStreamWhenStill || !streamView.isStreaming)

        // 3. Historical settled message uses setContentImmediately (animated == false).
        streamView.configure(markdown: "Historical message without flash.", messageID: "msg-hist-4", isStreaming: false)
        XCTAssertFalse(streamView.lastAppliedAnimated)

        // 4. Reduce Motion ON disables animator and contextViewFadeDuration immediately.
        reduceMotion = true
        streamView.applyReduceMotionPreference()
        XCTAssertNil(streamView.animator)
        XCTAssertEqual(streamView.contextViewFadeDuration, 0, accuracy: 0.001)
        XCTAssertFalse(streamView.isStreaming)
    }

    // MARK: - 6. Appearance Hot-Switch Deduplication, Long Reply (>4096pt) & Cache Clear

    @MainActor
    func test06_AppearanceDeduplicationLongReplyAndCacheClearOnLogout() async {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 720, height: 600),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .aqua)

        let bubble = AssistantBubbleRowView(session: session)
        bubble.configure(
            messageID: "msg-appearance",
            markdown: "Math $E=mc^2$ and `let value = 42`\n\n```swift\nfunc greet() -> String { \"hello\" }\n```",
            isStreaming: false,
            maxWidth: 500,
            onAsyncRelayout: {}
        )
        bubble.frame = NSRect(origin: .zero, size: bubble.measuredSize)
        window.contentView = bubble
        window.contentView?.layoutSubtreeIfNeeded()

        let streamView = bubble.markdownStreamViewForTesting
        let baselineRebuilds = streamView.appearanceRebuildCount

        // Redundant same-appearance calls must be deduplicated to 0 rebuilds.
        streamView.handleAppearanceChange(isDarkOverride: false)
        streamView.handleAppearanceChange(isDarkOverride: false)
        XCTAssertEqual(streamView.appearanceRebuildCount, baselineRebuilds)

        // Light -> Dark triggers exactly 1 rebuild.
        window.appearance = NSAppearance(named: .darkAqua)
        bubble.viewDidChangeEffectiveAppearance()
        streamView.handleAppearanceChange(isDarkOverride: true)
        XCTAssertEqual(streamView.appearanceRebuildCount, baselineRebuilds + 1)

        // Dark -> Light triggers exactly 1 rebuild.
        window.appearance = NSAppearance(named: .aqua)
        bubble.viewDidChangeEffectiveAppearance()
        streamView.handleAppearanceChange(isDarkOverride: false)
        XCTAssertEqual(streamView.appearanceRebuildCount, baselineRebuilds + 2)
        window.close()

        // Long reply (>4096pt) lays out cleanly without exceeding layout bounds or breaking scroll anchor.
        let longMarkdown = (1...120).map { idx in
            "### Section \(idx)\n\nThis is paragraph \(idx) verifying long-document stability in FairyMac with **bold**, *italic*, and `inlineCode_\(idx)` plus a formula $x_{\(idx)} = \(idx)^2$."
        }.joined(separator: "\n\n")
        let longBubble = AssistantBubbleRowView(session: session)
        longBubble.configure(messageID: "msg-tall", markdown: longMarkdown, isStreaming: false, maxWidth: 520, onAsyncRelayout: {})
        XCTAssertGreaterThan(longBubble.measuredSize.height, 4096, "Expected tall assistant bubble > 4096pt")

        // LRU cache hits for settled messages, bypass for streaming, and full clear on logout.
        FairyMacMarkdownCache.shared.clearAll()
        FairyMacMarkdownCache.shared.resetStats()
        _ = FairyMacMarkdownCache.shared.parseResult(for: "Settled **Markdown**", isStreaming: false)
        _ = FairyMacMarkdownCache.shared.parseResult(for: "Settled **Markdown**", isStreaming: false)
        XCTAssertEqual(FairyMacMarkdownCache.shared.hits, 1)
        let settledCount = FairyMacMarkdownCache.shared.count
        _ = FairyMacMarkdownCache.shared.parseResult(for: "Streaming **delta**", isStreaming: true)
        XCTAssertEqual(FairyMacMarkdownCache.shared.count, settledCount, "Streaming parse must bypass settled LRU cache")

        _ = await MarkdownPrecomputeActor.shared.precompute(markdown: "Actor settled **text**", isStreaming: false)
        let actorCountBefore = await MarkdownPrecomputeActor.shared.cacheCount()
        XCTAssertGreaterThanOrEqual(actorCountBefore, 1)

        _ = CodeHighlighter.current.highlight(key: nil, content: "let a = 1", language: "swift")
        XCTAssertGreaterThanOrEqual(CodeHighlighter.current.renderCache.count, 1)

        await session.logout()
        let actorCountAfter = await MarkdownPrecomputeActor.shared.cacheCount()
        XCTAssertEqual(FairyMacMarkdownCache.shared.count, 0, "Logout must clear FairyMacMarkdownCache")
        XCTAssertEqual(actorCountAfter, 0, "Logout must clear MarkdownPrecomputeActor cache")
        XCTAssertEqual(CodeHighlighter.current.renderCache.count, 0, "Logout must clear CodeHighlighter renderCache")
    }

    // MARK: - 7. Packaging / UpdaterVerifier 3 SPM .bundle Regression

    func test07_AppBundleInstallerAcceptsThreeSPMResourceBundlesAndStillBlocksTraversal() throws {
        let fm = FileManager.default
        let tempRoot = fm.temporaryDirectory.appendingPathComponent("fairy-v41-bundle-audit-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: tempRoot) }
        try fm.createDirectory(at: tempRoot, withIntermediateDirectories: true)

        let appDir = tempRoot.appendingPathComponent("Fairy.app", isDirectory: true)
        let macOSDir = appDir.appendingPathComponent("Contents/MacOS", isDirectory: true)
        let resourcesDir = appDir.appendingPathComponent("Contents/Resources", isDirectory: true)
        try fm.createDirectory(at: macOSDir, withIntermediateDirectories: true)
        try fm.createDirectory(at: resourcesDir, withIntermediateDirectories: true)

        try Data("#!/bin/sh\n".utf8).write(to: macOSDir.appendingPathComponent("Fairy"))
        try Data("<plist version=\"1.0\"><dict></dict></plist>".utf8)
            .write(to: appDir.appendingPathComponent("Contents/Info.plist"))

        // Populate all 3 SPM resource bundles generated by MarkdownView / Litext / SwiftMath.
        let requiredBundles = [
            "MarkdownView_MarkdownView.bundle",
            "Litext_Litext.bundle",
            "SwiftMath_SwiftMath.bundle",
        ]
        for bundleName in requiredBundles {
            let bundleDir = resourcesDir.appendingPathComponent(bundleName, isDirectory: true)
            let innerRes = bundleDir.appendingPathComponent("Contents/Resources", isDirectory: true)
            try fm.createDirectory(at: innerRes, withIntermediateDirectories: true)
            try Data("ok".utf8).write(to: innerRes.appendingPathComponent("resource.txt"))
        }

        let archiveURL = tempRoot.appendingPathComponent("Fairy-4.1.0.tar.gz")
        let tarResult = try runProcess(
            "/usr/bin/tar",
            ["--no-xattrs", "--no-mac-metadata", "-czf", archiveURL.path, "-C", tempRoot.path, "Fairy.app"],
            environment: ["COPYFILE_DISABLE": "1"]
        )
        XCTAssertEqual(tarResult, 0)

        let installer = AppBundleInstaller()
        XCTAssertNoThrow(try installer.auditTarArchive(at: archiveURL))

        let extractDir = tempRoot.appendingPathComponent("extracted", isDirectory: true)
        try fm.createDirectory(at: extractDir, withIntermediateDirectories: true)
        let extractedApp = try installer.extractArchiveSafely(at: archiveURL, into: extractDir)
        for bundleName in requiredBundles {
            let extractedBundle = extractedApp.appendingPathComponent("Contents/Resources/\(bundleName)")
            XCTAssertTrue(fm.fileExists(atPath: extractedBundle.path), "Expected extracted bundle \(bundleName)")
        }

        // Security invariant: escaping symlink inside a .bundle must STILL be rejected!
        let maliciousBundle = resourcesDir.appendingPathComponent("MarkdownView_MarkdownView.bundle/escape_link")
        try fm.createSymbolicLink(atPath: maliciousBundle.path, withDestinationPath: "/etc/passwd")
        let badArchiveURL = tempRoot.appendingPathComponent("Fairy-malicious.tar.gz")
        let badTarResult = try runProcess(
            "/usr/bin/tar",
            ["--no-xattrs", "--no-mac-metadata", "-czf", badArchiveURL.path, "-C", tempRoot.path, "Fairy.app"],
            environment: ["COPYFILE_DISABLE": "1"]
        )
        XCTAssertEqual(badTarResult, 0)
        XCTAssertThrowsError(try installer.auditTarArchive(at: badArchiveURL), "Escaping symlink inside SPM bundle must still be blocked")
    }

    private func runProcess(_ path: String, _ args: [String], environment: [String: String] = [:]) throws -> Int32 {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: path)
        proc.arguments = args
        if !environment.isEmpty {
            var merged = ProcessInfo.processInfo.environment
            for (k, v) in environment { merged[k] = v }
            proc.environment = merged
        }
        try proc.run()
        proc.waitUntilExit()
        return proc.terminationStatus
    }

    // MARK: - 8. Env-Gated Zero-Focus-Steal @2x Visual Proof Capture (4 PNGs, 0 XCTSkip)

    @MainActor
    func test08_CaptureV41VisualProofsWhenEnabled() async throws {
        guard let outputDir = ProcessInfo.processInfo.environment["FAIRY_CAPTURE_V41_MAC_DIR"],
              !outputDir.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return
        }

        let dirURL = URL(fileURLWithPath: outputDir, isDirectory: true)
        try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)

        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(
            id: "bot-v41-proof",
            userID: "user-v41",
            name: "Fairy Architect",
            avatarIcon: "clover",
            avatarColor: "cobalt",
            isPinned: true,
            isDefault: false,
            lastMessageAt: now,
            lastMessagePreview: "Fairy V4.1 Native Markdown",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-3600),
            updatedAt: now
        )
        let workspace = WorkspaceStore(session: session)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let richMarkdown = """
        # Fairy V4.1 Native Markdown

        Continuous selection now spans **bold**, *true italic*, *`italicMono`*, `inlineCode`, ~~strikethrough~~, and monochrome [Fairy Docs](https://fairy.eloxt.cn/docs).

        Inline mass-energy $E = mc^2$ and Gaussian integral:

        $$
        \\int_0^\\infty e^{-x^2}\\,dx = \\frac{\\sqrt{\\pi}}{2}
        $$

        > Pure AppKit `MarkdownStreamView` keeps zero cobalt blue and crisp SwiftMath rendering in Light & Dark modes.

        - [x] `Lakr233/MarkdownView` v4.9.4 static SPM
        - [x] Unified monochrome links & table expansion
        - [ ] Ship FairyMac V4.1 release

        ```swift
        struct StreamingEngine {
            let maxWidth: CGFloat = 560
            func render(_ markdown: String) -> Int {
                // Low-saturation syntax palette
                return markdown.count
            }
        }
        ```

        | Engine Layer | Capability | Status | Reference |
        | --- | --- | --- | --- |
        | Parser | `cmark-gfm` + *LaTeX repair* | Ready | [Parser Spec](https://fairy.eloxt.cn/parser) |
        | Layout | Cross-block *Litext* selection | Ready | [CoreText Guide](https://fairy.eloxt.cn/litext) |
        | Math | SwiftMath template inversion | Ready | $a^2 + b^2 = c^2$ |
        | Tables | Horizontal scroll + *Sheet* | Ready | `TableSheetWindow` |
        """

        let userMsg = MessageDTO(
            id: "msg-v41-u1",
            botID: bot.id,
            userID: "user-v41",
            seq: 1,
            role: .user,
            content: "Render a full V4.1 MarkdownView stress sample with LaTeX, Swift code, and a GFM table.",
            status: .completed,
            createdAt: now.addingTimeInterval(-30),
            updatedAt: now.addingTimeInterval(-30)
        )
        let assistantMsg = MessageDTO(
            id: "msg-v41-a1",
            botID: bot.id,
            userID: "user-v41",
            seq: 2,
            role: .assistant,
            content: richMarkdown,
            status: .completed,
            createdAt: now.addingTimeInterval(-10),
            updatedAt: now.addingTimeInterval(-10)
        )

        let thread = workspace.threadStore.state(for: bot.id)
        let ticket1 = thread.ledger.issueFetchTicket()
        thread.ledger.applySnapshot([userMsg, assistantMsg], ticket: ticket1, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        guard let mainWindow = mainWC.window else {
            return XCTFail("Expected MainWindowController window")
        }
        mainWindow.setFrame(NSRect(x: 120, y: 120, width: 1200, height: 960), display: true)
        mainWindow.appearance = NSAppearance(named: .aqua)
        mainWindow.orderBack(nil)
        mainWindow.contentView?.layoutSubtreeIfNeeded()
        await settleAsyncUI(650)

        // 01: Light Mode rich content (prose, inline & display LaTeX, Swift code block, GFM table, tasks, quote).
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("01-markdownview-light-rich-content.png"))

        // 02: Dark Mode hot-switch on the exact same rich window (verify SwiftMath white inversion & dark code/table).
        mainWindow.appearance = NSAppearance(named: .darkAqua)
        mainWindow.contentView?.v41SubtreeRefreshAppearance()
        await settleAsyncUI(550)
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("02-markdownview-dark-rich-content.png"))

        // 03: Expanded native TableSheetWindow (captured in Light mode for high-clarity table inspection).
        mainWindow.appearance = NSAppearance(named: .aqua)
        mainWindow.contentView?.v41SubtreeRefreshAppearance()
        await settleAsyncUI(350)
        let asstRow = mainWC.splitViewController.chatPaneController.messageScrollController.retainedRows.values
            .first(where: { $0.assistantBubbleViewForTesting != nil })
        guard let bubble = asstRow?.assistantBubbleViewForTesting,
              let tableSheet = bubble.presentFirstTableExpandSheet() else {
            return XCTFail("Expected TableSheetWindow to present for visual proof 03")
        }
        await settleAsyncUI(450)
        try captureWindow(tableSheet, to: dirURL.appendingPathComponent("03-markdownview-table-sheet-expanded.png"))
        mainWindow.endSheet(tableSheet)
        await settleAsyncUI(300)

        // 04: Simplified Chinese + Native Rich Cards coexistence (quoted user bubble + Chinese Markdown/LaTeX/Table + Todo & Approval cards).
        session.languageCoordinator.setPreference(.zhCN)
        let zhMarkdown = """
        ## 季度架构评估与公式汇总

        已完成 **MarkdownView v4.9.4** 接入：支持 *中文斜体与混排*、行内公式 $E = mc^2$、单色链接 [架构文档](https://fairy.eloxt.cn/zh) 与块级公式：

        $$
        \\sum_{k=1}^{n} k = \\frac{n(n+1)}{2}
        $$

        | 模块 | 渲染引擎 | 验证结果 |
        | --- | --- | --- |
        | 正文与公式 | `Litext` + `SwiftMath` | *通过* |
        | 表格展开 | `TableSheetWindow` | *通过* |
        """
        let zhUser = MessageDTO(
            id: "msg-v41-zh-u1",
            botID: bot.id,
            userID: "user-v41",
            seq: 3,
            role: .user,
            content: "请用中文总结本次评估，并附带待办清单与工具审批卡片。",
            status: .completed,
            replyToPreview: QuoteReplyPreviewDTO(
                messageID: assistantMsg.id,
                seq: 2,
                role: .assistant,
                snippet: "Fairy V4.1 Native Markdown",
                createdAt: now.addingTimeInterval(-10)
            ),
            createdAt: now.addingTimeInterval(-5),
            updatedAt: now.addingTimeInterval(-5)
        )
        let zhAssistant = MessageDTO(
            id: "msg-v41-zh-a1",
            botID: bot.id,
            userID: "user-v41",
            seq: 4,
            role: .assistant,
            content: zhMarkdown,
            status: .completed,
            todoItems: [
                TodoItemDTO(id: "t1", title: "接入 MarkdownView 静态 SPM 与 3 个资源包", status: .completed),
                TodoItemDTO(id: "t2", title: "完成 Light/Dark 公式反色与表格展开自检", status: .inProgress),
            ],
            approvals: [
                ToolApprovalDTO(
                    id: "appr-v41-1",
                    botID: bot.id,
                    messageID: "msg-v41-zh-a1",
                    sourceKey: "local:filesystem",
                    serviceLabel: "Local Workspace",
                    toolName: "filesystem.write_report",
                    humanTitle: "写入 V4.1 验证报告",
                    humanFields: [
                        ToolApprovalFieldDTO(label: "Path", value: "v4-1-markdownview-macos-report.md"),
                        ToolApprovalFieldDTO(label: "Format", value: "Markdown"),
                    ],
                    riskLevel: .write,
                    status: .pending
                )
            ],
            createdAt: now,
            updatedAt: now
        )
        let ticket2 = thread.ledger.issueFetchTicket()
        thread.ledger.applySnapshot([zhUser, zhAssistant], ticket: ticket2, hasMoreBefore: false)
        thread.bumpVersion()
        mainWindow.contentView?.layoutSubtreeIfNeeded()
        await settleAsyncUI(650)
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("04-markdownview-zh-cn-and-cards.png"))

        mainWindow.orderOut(nil)
        mainWC.tearDownWorkspace()
    }

    @MainActor
    private func captureWindow(_ window: NSWindow, to url: URL) throws {
        window.contentView?.layoutSubtreeIfNeeded()
        window.displayIfNeeded()

        guard let captureView = window.contentView?.superview ?? window.contentView else {
            return XCTFail("Window has no renderable view for \(url.lastPathComponent)")
        }
        let bounds = captureView.bounds
        let scale: CGFloat = 2.0
        let pixelW = max(1, Int((bounds.width * scale).rounded()))
        let pixelH = max(1, Int((bounds.height * scale).rounded()))

        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: pixelW,
            pixelsHigh: pixelH,
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: true,
            isPlanar: false,
            colorSpaceName: .deviceRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        ) else {
            return XCTFail("Failed to allocate @2x bitmap for \(url.lastPathComponent)")
        }
        rep.size = bounds.size
        captureView.cacheDisplay(in: bounds, to: rep)

        guard let pngData = rep.representation(using: .png, properties: [:]) else {
            return XCTFail("Failed to encode PNG for \(url.lastPathComponent)")
        }
        try pngData.write(to: url, options: .atomic)
        XCTAssertTrue(FileManager.default.fileExists(atPath: url.path))
        XCTAssertGreaterThan(pngData.count, 4096)
    }
}

private extension NSView {
    @MainActor
    func v41SubtreeRefreshAppearance() {
        viewDidChangeEffectiveAppearance()
        for child in subviews {
            child.v41SubtreeRefreshAppearance()
        }
    }
}
