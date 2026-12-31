import CoreText
import FairyCore
import Litext
import LitextAnimation
import MarkdownParser
import MarkdownView
import SwiftUI
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class MarkdownViewIntegrationTests: XCTestCase {
    // MARK: - Helpers

    private func rgbaComponents(
        of color: UIColor,
        style: UIUserInterfaceStyle
    ) -> (r: CGFloat, g: CGFloat, b: CGFloat, a: CGFloat) {
        let resolved = color.resolvedColor(with: UITraitCollection(userInterfaceStyle: style))
        var r: CGFloat = 0
        var g: CGFloat = 0
        var b: CGFloat = 0
        var a: CGFloat = 0
        resolved.getRed(&r, green: &g, blue: &b, alpha: &a)
        return (r, g, b, a)
    }

    private func averageInkLuminance(of image: UIImage) -> CGFloat? {
        guard let cgImage = image.cgImage else { return nil }
        let width = cgImage.width
        let height = cgImage.height
        guard width > 0, height > 0 else { return nil }

        var pixels = [UInt8](repeating: 0, count: width * height * 4)
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: &pixels,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: width * 4,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return nil
        }
        ctx.draw(cgImage, in: CGRect(x: 0, y: 0, width: width, height: height))

        var luminanceSum: CGFloat = 0
        var inkCount = 0
        for i in stride(from: 0, to: pixels.count, by: 4) {
            let alpha = CGFloat(pixels[i + 3]) / 255.0
            guard alpha > 0.35 else { continue }
            let r = min(1, CGFloat(pixels[i]) / 255.0 / alpha)
            let g = min(1, CGFloat(pixels[i + 1]) / 255.0 / alpha)
            let b = min(1, CGFloat(pixels[i + 2]) / 255.0 / alpha)
            luminanceSum += 0.2126 * r + 0.7152 * g + 0.0722 * b
            inkCount += 1
        }
        guard inkCount > 0 else { return nil }
        return luminanceSum / CGFloat(inkCount)
    }

    // MARK: - 1. FairyMarkdownParser & MathPlaceholderRepair

    func testParserAndMathPlaceholderRepairHandlesAllLatexDelimitersAndNestedBlocks() {
        let markdown = """
        # Heading with $E = mc^2$

        Inline dollar math $a^2 + b^2 = c^2$ and paren math \\(\\alpha + \\beta = \\gamma\\).

        $$
        \\int_0^{\\infty} e^{-x^2}\\,dx = \\frac{\\sqrt{\\pi}}{2}
        $$

        \\[
        \\sum_{k=1}^{n} k = \\frac{n(n+1)}{2}
        \\]

        > Quoted equation **$F = ma$** with `literal_code`

        - List item with math $x_1 + x_2$
        - [x] Completed task with $\\theta$
        - [ ] Pending task

        | Metric | Formula |
        | :--- | ---: |
        | Energy | $E = hf$ |
        """

        let result = FairyMarkdownParser.parse(markdown)
        XCTAssertFalse(result.mathContext.isEmpty, "LaTeX expressions must populate mathContext")

        let repairedBlocks = result.documentByRepairingInlineMathPlaceholders()
        XCTAssertFalse(repairedBlocks.isEmpty)

        var mathNodes: [String] = []
        var leakedMathPlaceholdersInCode: [String] = []
        var sawLiteralCode = false

        func inspect(inline: MarkdownInlineNode) {
            switch inline {
            case let .math(content, _):
                mathNodes.append(content)
            case let .code(content):
                if MarkdownParser.typeForReplacementText(content) == .math {
                    leakedMathPlaceholdersInCode.append(content)
                }
                if content == "literal_code" {
                    sawLiteralCode = true
                }
            case let .emphasis(children), let .strong(children), let .strikethrough(children):
                children.forEach(inspect(inline:))
            case let .link(_, children), let .image(_, children):
                children.forEach(inspect(inline:))
            default:
                break
            }
        }

        func inspect(block: MarkdownBlockNode) {
            switch block {
            case let .paragraph(inlines), let .heading(_, inlines):
                inlines.forEach(inspect(inline:))
            case let .blockquote(children):
                children.forEach(inspect(block:))
            case let .bulletedList(_, items), let .numberedList(_, _, items):
                items.forEach { $0.children.forEach(inspect(block:)) }
            case let .taskList(_, items):
                items.forEach { $0.children.forEach(inspect(block:)) }
            case let .table(_, rows):
                for row in rows {
                    for cell in row.cells {
                        cell.content.forEach(inspect(inline:))
                    }
                }
            case .codeBlock, .thematicBreak:
                break
            }
        }

        repairedBlocks.forEach(inspect(block:))

        XCTAssertTrue(
            leakedMathPlaceholdersInCode.isEmpty,
            "Repaired AST must contain zero unrepaired math placeholders in .code nodes: \(leakedMathPlaceholdersInCode)"
        )
        XCTAssertTrue(sawLiteralCode, "Genuine inline code spans must remain .code nodes")
        XCTAssertGreaterThanOrEqual(mathNodes.count, 6, "Expected inline and block math nodes across all delimiters")
        XCTAssertTrue(mathNodes.contains(where: { $0.contains("E = mc^2") }))
        XCTAssertTrue(mathNodes.contains(where: { $0.contains("a^2 + b^2 = c^2") }))
        XCTAssertTrue(mathNodes.contains(where: { $0.contains("\\alpha + \\beta") }))
        XCTAssertTrue(mathNodes.contains(where: { $0.contains("\\int_0") }))
        XCTAssertTrue(mathNodes.contains(where: { $0.contains("\\sum_{k=1}^{n}") }))
        XCTAssertTrue(mathNodes.contains(where: { $0.contains("E = hf") }))
    }

    func testParserRepairsSyntheticCodeWrappedMathPlaceholderInNestedStructures() {
        let placeholder0 = MarkdownParser.replacementText(for: .math, identifier: "0")
        let placeholder1 = MarkdownParser.replacementText(for: .math, identifier: "1")
        let unknownPlaceholder = MarkdownParser.replacementText(for: .math, identifier: "99")

        let syntheticBlocks: [MarkdownBlockNode] = [
            .paragraph(content: [
                .code(placeholder0),
                .text(" and "),
                .code("literal_code"),
                .text(" and "),
                .code(unknownPlaceholder),
            ]),
            .blockquote(children: [
                .paragraph(content: [.emphasis(children: [.code(placeholder1)])]),
            ]),
            .heading(level: 2, content: [.strong(children: [.code(placeholder0)])]),
            .bulletedList(isTight: true, items: [
                RawListItem(children: [.paragraph(content: [.link(destination: "https://fairy.eloxt.cn", children: [.code(placeholder1)])])]),
            ]),
            .taskList(isTight: true, items: [
                RawTaskListItem(isCompleted: true, children: [.paragraph(content: [.code(placeholder0)])]),
            ]),
            .table(columnAlignments: [.left], rows: [
                RawTableRow(cells: [RawTableCell(content: [.code(placeholder1)])]),
            ]),
        ]

        func collectNodes(from blocks: [MarkdownBlockNode]) -> (math: [(String, String)], code: [String]) {
            var math: [(String, String)] = []
            var code: [String] = []
            func walk(inline: MarkdownInlineNode) {
                switch inline {
                case let .math(content, id):
                    math.append((content, id))
                case let .code(text):
                    code.append(text)
                case let .emphasis(children), let .strong(children), let .strikethrough(children):
                    children.forEach(walk(inline:))
                case let .link(_, children), let .image(_, children):
                    children.forEach(walk(inline:))
                default:
                    break
                }
            }
            func walk(block: MarkdownBlockNode) {
                switch block {
                case let .paragraph(inlines), let .heading(_, inlines):
                    inlines.forEach(walk(inline:))
                case let .blockquote(children):
                    children.forEach(walk(block:))
                case let .bulletedList(_, items), let .numberedList(_, _, items):
                    items.forEach { $0.children.forEach(walk(block:)) }
                case let .taskList(_, items):
                    items.forEach { $0.children.forEach(walk(block:)) }
                case let .table(_, rows):
                    rows.forEach { $0.cells.forEach { $0.content.forEach(walk(inline:)) } }
                case .codeBlock, .thematicBreak:
                    break
                }
            }
            blocks.forEach(walk(block:))
            return (math, code)
        }

        let before = collectNodes(from: syntheticBlocks)
        XCTAssertEqual(before.math.count, 0, "Synthetic input starts with zero .math nodes")
        XCTAssertEqual(before.code.filter { $0 == placeholder0 || $0 == placeholder1 }.count, 6)

        let repaired = FairyMarkdownParser.repairInlineMathPlaceholders(
            in: syntheticBlocks,
            mathContext: [0: "E = mc^2", 1: "\\alpha + \\beta"]
        )
        let after = collectNodes(from: repaired)
        XCTAssertEqual(after.math.count, 6, "All 6 code-wrapped math placeholders must be repaired into .math nodes")
        XCTAssertEqual(after.math.filter { $0.0 == "E = mc^2" && $0.1 == placeholder0 }.count, 3)
        XCTAssertEqual(after.math.filter { $0.0 == "\\alpha + \\beta" && $0.1 == placeholder1 }.count, 3)
        XCTAssertEqual(after.code.filter { $0 == placeholder0 || $0 == placeholder1 }.count, 0)
        XCTAssertTrue(after.code.contains("literal_code"), "Genuine inline code must remain untouched")
        XCTAssertTrue(after.code.contains(unknownPlaceholder), "Unmapped placeholder index must be preserved safely")
    }

    func testParserHandlesComplexGFMConstructsAndStreamingTail() {
        let gfm = """
        # Level 1
        ## Level 2
        ### Level 3

        Paragraph with **bold**, *italic*, ~~strikethrough~~, `inline()`, and https://fairy.eloxt.cn.

        1. Ordered one
           - Nested bullet A
           - Nested bullet B
        2. Ordered two

        - [x] Done task
        - [ ] Open task

        > Blockquote line 1
        >
        > > Nested quote

        ```swift
        struct Sample {
            let value: Int = 42
        }
        ```

        | Col A | Col B | Col C |
        | :--- | :---: | ---: |
        | **Bold** | `code` | 123 |

        ---
        """

        let blocks = FairyMarkdownParser.repairedBlocks(from: gfm)

        var hasHeading = false
        var hasParagraph = false
        var hasNumberedList = false
        var hasTaskList = false
        var hasBlockquote = false
        var hasCodeBlock = false
        var hasTable = false
        var hasThematicBreak = false
        var hasStrikethrough = false
        var hasAutolink = false

        func walk(inline: MarkdownInlineNode) {
            switch inline {
            case .strikethrough:
                hasStrikethrough = true
            case let .link(dest, children):
                if dest.contains("https://fairy.eloxt.cn") {
                    hasAutolink = true
                }
                children.forEach(walk(inline:))
            case let .emphasis(children), let .strong(children), let .image(_, children):
                children.forEach(walk(inline:))
            default:
                break
            }
        }

        func walk(block: MarkdownBlockNode) {
            switch block {
            case let .heading(_, inlines):
                hasHeading = true
                inlines.forEach(walk(inline:))
            case let .paragraph(inlines):
                hasParagraph = true
                inlines.forEach(walk(inline:))
            case let .numberedList(_, _, items):
                hasNumberedList = true
                items.forEach { $0.children.forEach(walk(block:)) }
            case let .bulletedList(_, items):
                items.forEach { $0.children.forEach(walk(block:)) }
            case let .taskList(_, items):
                hasTaskList = true
                items.forEach { $0.children.forEach(walk(block:)) }
            case let .blockquote(children):
                hasBlockquote = true
                children.forEach(walk(block:))
            case let .codeBlock(fenceInfo, content):
                hasCodeBlock = true
                XCTAssertEqual(fenceInfo, "swift")
                XCTAssertTrue(content.contains("struct Sample"))
            case let .table(alignments, rows):
                hasTable = true
                XCTAssertEqual(alignments.count, 3)
                XCTAssertEqual(rows.count, 2)
            case .thematicBreak:
                hasThematicBreak = true
            }
        }

        blocks.forEach(walk(block:))

        XCTAssertTrue(hasHeading)
        XCTAssertTrue(hasParagraph)
        XCTAssertTrue(hasNumberedList)
        XCTAssertTrue(hasTaskList)
        XCTAssertTrue(hasBlockquote)
        XCTAssertTrue(hasCodeBlock)
        XCTAssertTrue(hasTable)
        XCTAssertTrue(hasThematicBreak)
        XCTAssertTrue(hasStrikethrough)
        XCTAssertTrue(hasAutolink)

        let unclosedStream = "Streaming snippet:\n```swift\nlet x = 1"
        let streamBlocks = FairyMarkdownParser.repairedBlocks(from: unclosedStream, isStreaming: true)
        XCTAssertFalse(streamBlocks.isEmpty)
    }

    // MARK: - 2. FairyIOSMarkdownTheme Exact UI&UX Tokens & Contrast

    func testFairyIOSMarkdownThemeResolvesExactUIUXTokensAndContrast() throws {
        let theme = FairyIOSMarkdownTheme.default
        let lightTraits = UITraitCollection(userInterfaceStyle: .light)
        let darkTraits = UITraitCollection(userInterfaceStyle: .dark)

        // Exact iOS Font sizes, weights & traits
        func fontWeight(of font: UIFont) -> UIFont.Weight {
            let traitsDict = font.fontDescriptor.object(forKey: .traits) as? [UIFontDescriptor.TraitKey: Any]
            let raw = (traitsDict?[.weight] as? NSNumber)?.doubleValue ?? 0
            return UIFont.Weight(rawValue: CGFloat(raw))
        }
        XCTAssertEqual(theme.fonts.body.pointSize, 15.5, accuracy: 0.01)
        XCTAssertEqual(fontWeight(of: theme.fonts.body).rawValue, UIFont.Weight.regular.rawValue, accuracy: 0.05)
        XCTAssertEqual(theme.fonts.bold.pointSize, 15.5, accuracy: 0.01)
        XCTAssertGreaterThanOrEqual(fontWeight(of: theme.fonts.bold).rawValue, UIFont.Weight.semibold.rawValue - 0.05)
        XCTAssertEqual(theme.fonts.italic.pointSize, 15.5, accuracy: 0.01)
        XCTAssertTrue(theme.fonts.italic.fontDescriptor.symbolicTraits.contains(.traitItalic))
        XCTAssertEqual(theme.fonts.title.pointSize, 17.5, accuracy: 0.01)
        XCTAssertGreaterThanOrEqual(fontWeight(of: theme.fonts.title).rawValue, UIFont.Weight.semibold.rawValue - 0.05)
        XCTAssertEqual(theme.fonts.largeTitle.pointSize, 19.5, accuracy: 0.01)
        XCTAssertGreaterThanOrEqual(fontWeight(of: theme.fonts.largeTitle).rawValue, UIFont.Weight.semibold.rawValue - 0.05)
        XCTAssertEqual(theme.fonts.codeInline.pointSize, 14.0, accuracy: 0.01)
        XCTAssertTrue(theme.fonts.codeInline.fontDescriptor.symbolicTraits.contains(.traitMonoSpace))
        XCTAssertEqual(theme.fonts.code.pointSize, 13.0, accuracy: 0.01)
        XCTAssertTrue(theme.fonts.code.fontDescriptor.symbolicTraits.contains(.traitMonoSpace))
        XCTAssertEqual(theme.fonts.footnote.pointSize, 12.5, accuracy: 0.01)

        // Exact iOS Spacings & Sizes
        XCTAssertEqual(theme.spacings.final, 0, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.paragraph, 10, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.headingBefore, 14, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.general, 8, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.list, 5, accuracy: 0.01)
        XCTAssertEqual(theme.spacings.cell, 24, accuracy: 0.01)
        XCTAssertEqual(theme.sizes.bullet, 4, accuracy: 0.01)

        // Exact iOS Colors
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.body, style: .light), "#171717")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.body, style: .dark), "#F2F2F2")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.highlight, style: .light), "#171717")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.highlight, style: .dark), "#F2F2F2")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.code, style: .light), "#171717")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.code, style: .dark), "#F2F2F2")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.codeBlockBackground, style: .light), "#FAFAFC")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.codeBlockBackground, style: .dark), "#1B1B1E")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.codeBlockBarBackground, style: .light), "#F0F0F3")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.colors.codeBlockBarBackground, style: .dark), "#252529")

        // Alpha-bearing colors: emphasis, codeBackground, selectionBackground, linkHighlightBackground
        let empLight = rgbaComponents(of: theme.colors.emphasis, style: .light)
        let empDark = rgbaComponents(of: theme.colors.emphasis, style: .dark)
        XCTAssertEqual(empLight.a, 0.32, accuracy: 0.005)
        XCTAssertEqual(empDark.a, 0.36, accuracy: 0.005)

        let codeBgLight = rgbaComponents(of: theme.colors.codeBackground, style: .light)
        let codeBgDark = rgbaComponents(of: theme.colors.codeBackground, style: .dark)
        XCTAssertEqual(codeBgLight.a, 0.06, accuracy: 0.005)
        XCTAssertEqual(codeBgDark.a, 0.10, accuracy: 0.005)

        let selectionColor = try XCTUnwrap(theme.colors.selectionBackground, "selectionBackground must never be nil")
        let selLight = rgbaComponents(of: selectionColor, style: .light)
        let selDark = rgbaComponents(of: selectionColor, style: .dark)
        XCTAssertEqual(MonochromeTokens.hexString(of: selectionColor, style: .light), "#171717")
        XCTAssertEqual(selLight.a, 0.15, accuracy: 0.005)
        XCTAssertEqual(MonochromeTokens.hexString(of: selectionColor, style: .dark), "#F2F2F2")
        XCTAssertEqual(selDark.a, 0.20, accuracy: 0.005)

        let linkHlLight = rgbaComponents(of: FairyIOSMarkdownTheme.linkHighlightBackgroundUI, style: .light)
        let linkHlDark = rgbaComponents(of: FairyIOSMarkdownTheme.linkHighlightBackgroundUI, style: .dark)
        XCTAssertEqual(MonochromeTokens.hexString(of: FairyIOSMarkdownTheme.linkHighlightBackgroundUI, style: .light), "#171717")
        XCTAssertEqual(linkHlLight.a, 0.10, accuracy: 0.005)
        XCTAssertEqual(MonochromeTokens.hexString(of: FairyIOSMarkdownTheme.linkHighlightBackgroundUI, style: .dark), "#F2F2F2")
        XCTAssertEqual(linkHlDark.a, 0.14, accuracy: 0.005)

        // Exact iOS Table Tokens
        XCTAssertEqual(theme.table.cornerRadius, 12, accuracy: 0.01)
        XCTAssertEqual(theme.table.borderWidth, 0.5, accuracy: 0.01)
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.table.headerBackgroundColor, style: .light), "#F0F0F3")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.table.headerBackgroundColor, style: .dark), "#27272B")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.table.cellBackgroundColor, style: .light), "#FFFFFF")
        XCTAssertEqual(MonochromeTokens.hexString(of: theme.table.cellBackgroundColor, style: .dark), "#1B1B1E")
        XCTAssertEqual(rgbaComponents(of: theme.table.stripeCellBackgroundColor, style: .light).a, 0.025, accuracy: 0.005)
        XCTAssertEqual(rgbaComponents(of: theme.table.stripeCellBackgroundColor, style: .dark).a, 0.03, accuracy: 0.005)

        // Exact 8-token dual-platform unified Syntax Palette
        let expectedSyntax: [(String, UIColor, String, String, CGFloat)] = [
            ("comment", theme.syntax.comment, "#86868B", "#7A7A80", 3.0),
            ("keyword", theme.syntax.keyword, "#7E3AA0", "#C892E8", 4.5),
            ("string", theme.syntax.string, "#16804A", "#52C994", 4.5),
            ("number", theme.syntax.number, "#B8640B", "#EBB354", 4.0),
            ("type", theme.syntax.type, "#355378", "#95B4D8", 4.5),
            ("attribute", theme.syntax.attribute, "#525257", "#AEAEB2", 4.5),
            ("meta", theme.syntax.meta, "#8A6D1B", "#D4B55D", 4.5),
            ("variable", theme.syntax.variable, "#A84448", "#E08C8F", 4.5),
        ]
        for (name, color, expectedLight, expectedDark, minRatio) in expectedSyntax {
            XCTAssertEqual(MonochromeTokens.hexString(of: color, style: .light), expectedLight, "Light syntax.\(name) mismatch")
            XCTAssertEqual(MonochromeTokens.hexString(of: color, style: .dark), expectedDark, "Dark syntax.\(name) mismatch")
            let lightRatio = FairyIOSMarkdownTheme.contrastRatio(
                between: color,
                and: theme.colors.codeBlockBackground,
                traits: lightTraits
            )
            let darkRatio = FairyIOSMarkdownTheme.contrastRatio(
                between: color,
                and: theme.colors.codeBlockBackground,
                traits: darkTraits
            )
            XCTAssertGreaterThanOrEqual(lightRatio, minRatio, "Light syntax.\(name) contrast \(lightRatio) below \(minRatio)")
            XCTAssertGreaterThanOrEqual(darkRatio, minRatio, "Dark syntax.\(name) contrast \(darkRatio) below \(minRatio)")
        }

        // WCAG AAA contrast on assistant bubble background (#F3F3F5 light / #202023 dark)
        let lightBodyContrast = FairyIOSMarkdownTheme.contrastRatio(
            between: theme.colors.body,
            and: MonochromeTokens.assistantBubbleUI,
            traits: lightTraits
        )
        let darkBodyContrast = FairyIOSMarkdownTheme.contrastRatio(
            between: theme.colors.body,
            and: MonochromeTokens.assistantBubbleUI,
            traits: darkTraits
        )
        XCTAssertGreaterThanOrEqual(lightBodyContrast, 7.0)
        XCTAssertGreaterThanOrEqual(darkBodyContrast, 7.0)
    }

    // MARK: - 3. Pitfall Guards: Selection, Link Highlight, Inline Decoration, SwiftMath Rebuild, ReduceMotion

    func testStreamViewExplicitMonochromeSelectionAndLinkHighlightColors() throws {
        let view = FairyMarkdownStreamView()
        let selectionBg = try XCTUnwrap(view.textLabelView.selectionBackgroundColor)
        let linkHighlight = try XCTUnwrap(view.textLabelView.linkHighlightColor)

        XCTAssertEqual(rgbaComponents(of: selectionBg, style: .light).a, 0.15, accuracy: 0.005)
        XCTAssertEqual(rgbaComponents(of: selectionBg, style: .dark).a, 0.20, accuracy: 0.005)
        XCTAssertEqual(rgbaComponents(of: linkHighlight, style: .light).a, 0.10, accuracy: 0.005)
        XCTAssertEqual(rgbaComponents(of: linkHighlight, style: .dark).a, 0.14, accuracy: 0.005)
        XCTAssertNotNil(view.inlineDecorationCacheKey)
        XCTAssertEqual(view.inlineDecorationCacheKey, FairyMarkdownStreamView().inlineDecorationCacheKey)
    }

    func testInlineDecorationLinkUnderlineTrueItalicEmphasisAndTrailingNewlineTrim() throws {
        let view = FairyMarkdownStreamView()
        view.configure(
            markdown: "Visit [Fairy](https://fairy.eloxt.cn) for *italic emphasis* and ***bold italic***.\n\n\n",
            messageID: "msg-inline-decor",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )

        let attributed = view.textLabelView.attributedText
        let fullString = attributed.string as NSString
        XCTAssertFalse(
            attributed.string.hasSuffix("\n") || attributed.string.hasSuffix("\r"),
            "applyDocument must strip trailing newlines to keep bubble vertical padding symmetrical"
        )

        // Verify `.link` gets a single underline tinted with `inkMutedUI`.
        let linkRange = fullString.range(of: "Fairy")
        XCTAssertNotEqual(linkRange.location, NSNotFound)
        let linkAttrs = attributed.attributes(at: linkRange.location, effectiveRange: nil)
        XCTAssertNotNil(linkAttrs[.link])
        XCTAssertEqual(linkAttrs[.underlineStyle] as? Int, NSUnderlineStyle.single.rawValue)
        XCTAssertEqual(linkAttrs[.underlineColor] as? UIColor, MonochromeTokens.inkMutedUI)

        // Verify `*italic emphasis*` removes MarkdownView's thick underline and uses true italic font.
        let italicRange = fullString.range(of: "italic emphasis")
        XCTAssertNotEqual(italicRange.location, NSNotFound)
        let italicAttrs = attributed.attributes(at: italicRange.location, effectiveRange: nil)
        XCTAssertNil(italicAttrs[.underlineStyle], "Emphasis must not use thick underline")
        let italicFont = try XCTUnwrap(italicAttrs[.font] as? UIFont)
        XCTAssertTrue(
            italicFont.fontDescriptor.symbolicTraits.contains(.traitItalic),
            "Emphasis must render with true italic font"
        )

        // Verify `***bold italic***` preserves both bold and italic traits without thick underline.
        let boldItalicRange = fullString.range(of: "bold italic")
        XCTAssertNotEqual(boldItalicRange.location, NSNotFound)
        let boldItalicAttrs = attributed.attributes(at: boldItalicRange.location, effectiveRange: nil)
        XCTAssertNil(boldItalicAttrs[.underlineStyle])
        let boldItalicFont = try XCTUnwrap(boldItalicAttrs[.font] as? UIFont)
        XCTAssertTrue(boldItalicFont.fontDescriptor.symbolicTraits.contains(.traitBold))
        XCTAssertTrue(boldItalicFont.fontDescriptor.symbolicTraits.contains(.traitItalic))

        // Also verify direct `decorate(inlineText:theme:)` override applies the exact same rules.
        let synthetic = NSMutableAttributedString(string: "LinkAndEmph", attributes: [.font: view.theme.fonts.body])
        synthetic.addAttribute(.link, value: "https://fairy.eloxt.cn", range: NSRange(location: 0, length: 4))
        synthetic.addAttributes(
            [.underlineStyle: NSUnderlineStyle.thick.rawValue, .underlineColor: view.theme.colors.emphasis],
            range: NSRange(location: 7, length: 4)
        )
        let decorated = view.decorate(inlineText: synthetic, theme: view.theme)
        XCTAssertEqual(decorated.attribute(.underlineStyle, at: 0, effectiveRange: nil) as? Int, NSUnderlineStyle.single.rawValue)
        XCTAssertEqual(decorated.attribute(.underlineColor, at: 0, effectiveRange: nil) as? UIColor, MonochromeTokens.inkMutedUI)
        XCTAssertNil(decorated.attribute(.underlineStyle, at: 7, effectiveRange: nil))
        let directItalic = try XCTUnwrap(decorated.attribute(.font, at: 7, effectiveRange: nil) as? UIFont)
        XCTAssertTrue(directItalic.fontDescriptor.symbolicTraits.contains(.traitItalic))
    }

    func testSwiftMathRebuildsBakedFormulaBitmapsOnAppearanceChange() async throws {
        defer { WindowAppearanceController.apply(.system) }

        let view = FairyMarkdownStreamView()
        view.configure(
            markdown: "Energy relation: $E = mc^2$",
            messageID: "msg-math-appearance",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default,
            interfaceStyleOverride: .light
        )

        let lightMathImage = try XCTUnwrap(
            view.content.rendered.values.first?.image,
            "SwiftMath must render a bitmap for $E = mc^2$ in Light mode"
        )
        let lightLuminance = try XCTUnwrap(averageInkLuminance(of: lightMathImage))
        XCTAssertLessThan(lightLuminance, 0.25, "Light-mode SwiftMath ink must be dark (#171717), got \(lightLuminance)")

        // Trigger appearance rebuild via direct handler to Dark mode, then send duplicate notifications
        // across all 3 channels (direct trait change, SwiftUI configure override, WindowAppearanceController).
        // Exact deduplication must ensure strictly 1 rebuild and 1 applyDocument call.
        let beforeRebuilds = view.appearanceRebuildCount
        let beforeApplies = view.documentApplyCount
        view.handleAppearanceChange(targetStyle: .dark)
        view.handleAppearanceChange(targetStyle: .dark)
        view.configure(
            markdown: "Energy relation: $E = mc^2$",
            messageID: "msg-math-appearance",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default,
            interfaceStyleOverride: .dark
        )
        WindowAppearanceController.apply(.dark)
        try? await Task.sleep(nanoseconds: 50_000_000)

        XCTAssertEqual(view.appearanceRebuildCount, beforeRebuilds + 1, "Single Light->Dark switch must rebuild exactly once")
        XCTAssertEqual(view.documentApplyCount, beforeApplies + 1, "Single Light->Dark switch must not run redundant invalidateInlineDecoration double-rebuild")

        let darkMathImage = try XCTUnwrap(
            view.content.rendered.values.first?.image,
            "SwiftMath must rebuild a bitmap for $E = mc^2$ in Dark mode"
        )
        let darkLuminance = try XCTUnwrap(averageInkLuminance(of: darkMathImage))
        XCTAssertGreaterThan(darkLuminance, 0.75, "Dark-mode SwiftMath ink must invert to light (#F2F2F2), got \(darkLuminance)")

        // Switch Dark -> Light via WindowAppearanceController + redundant channels -> strictly +1 more rebuild.
        WindowAppearanceController.apply(.light)
        try? await Task.sleep(nanoseconds: 50_000_000)
        view.handleAppearanceChange(targetStyle: .light)
        view.configure(
            markdown: "Energy relation: $E = mc^2$",
            messageID: "msg-math-appearance",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default,
            interfaceStyleOverride: .light
        )
        XCTAssertEqual(view.appearanceRebuildCount, beforeRebuilds + 2, "Single Dark->Light switch must rebuild exactly once")
        let restoredLightImage = try XCTUnwrap(view.content.rendered.values.first?.image)
        let restoredLuminance = try XCTUnwrap(averageInkLuminance(of: restoredLightImage))
        XCTAssertLessThan(restoredLuminance, 0.25, "Switching back to Light via WindowAppearanceController must restore dark ink")
    }

    func testTableCellsAndExpandedTableContentsReceiveSingleLinkUnderlineTrueItalicAndMonochromeHighlight() throws {
        let markdown = """
        | Item | Notes |
        | :--- | :--- |
        | [Fairy Docs](https://fairy.eloxt.cn) | *table italic* and ***bold italic*** |

        ```swift
        let untouched = "code_block"
        ```
        """

        let view = FairyMarkdownStreamView()
        view.frame = CGRect(x: 0, y: 0, width: 320, height: 400)
        view.configure(
            markdown: markdown,
            messageID: "msg-table-styling",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        view.layoutIfNeeded()

        let cellLabels = view.embeddedTableCellLabelsForTesting
        XCTAssertGreaterThanOrEqual(cellLabels.count, 4, "Expected header + body TextLabelView cells in embedded TableView")

        for cell in cellLabels {
            let linkHl = try XCTUnwrap(cell.linkHighlightColor, "Table cell must set explicit monochrome linkHighlightColor")
            XCTAssertEqual(rgbaComponents(of: linkHl, style: .light).a, 0.10, accuracy: 0.005)
            XCTAssertEqual(rgbaComponents(of: linkHl, style: .dark).a, 0.14, accuracy: 0.005)
            let selBg = try XCTUnwrap(cell.selectionBackgroundColor, "Table cell must set explicit monochrome selectionBackgroundColor")
            XCTAssertEqual(rgbaComponents(of: selBg, style: .light).a, 0.15, accuracy: 0.005)
            XCTAssertEqual(rgbaComponents(of: selBg, style: .dark).a, 0.20, accuracy: 0.005)
        }

        let linkCell = try XCTUnwrap(cellLabels.first(where: { $0.attributedText.string.contains("Fairy Docs") }))
        let linkRange = (linkCell.attributedText.string as NSString).range(of: "Fairy Docs")
        let linkAttrs = linkCell.attributedText.attributes(at: linkRange.location, effectiveRange: nil)
        XCTAssertNotNil(linkAttrs[.link])
        XCTAssertEqual(linkAttrs[.underlineStyle] as? Int, NSUnderlineStyle.single.rawValue)
        XCTAssertEqual(linkAttrs[.underlineColor] as? UIColor, MonochromeTokens.inkMutedUI)

        let emphasisCell = try XCTUnwrap(cellLabels.first(where: { $0.attributedText.string.contains("table italic") }))
        let emphRange = (emphasisCell.attributedText.string as NSString).range(of: "table italic")
        let emphAttrs = emphasisCell.attributedText.attributes(at: emphRange.location, effectiveRange: nil)
        XCTAssertNil(emphAttrs[.underlineStyle], "Table cell *emphasis* must remove thick underline")
        let emphFont = try XCTUnwrap(emphAttrs[.font] as? UIFont)
        XCTAssertTrue(
            emphFont.fontDescriptor.symbolicTraits.contains(.traitItalic) || emphFont.fontDescriptor.matrix.c > 0.1,
            "Table cell *emphasis* must render with italic typography"
        )

        // Verify stored TableView.contents (consumed by TableSheetContent -> TableSheetViewController) is also styled.
        let tableView = try XCTUnwrap(view.embeddedTableViewsForTesting.first)
        var inspectedStoredContents = false
        for child in Mirror(reflecting: tableView).children where child.label == "contents" {
            if let rows = child.value as? [[NSAttributedString]] {
                inspectedStoredContents = true
                let flatCells = rows.flatMap { $0 }
                let storedLink = try XCTUnwrap(flatCells.first(where: { $0.string.contains("Fairy Docs") }))
                let storedLinkRange = (storedLink.string as NSString).range(of: "Fairy Docs")
                XCTAssertEqual(
                    storedLink.attribute(.underlineStyle, at: storedLinkRange.location, effectiveRange: nil) as? Int,
                    NSUnderlineStyle.single.rawValue,
                    "Stored table contents for TableSheetViewController must carry single link underline"
                )
                let storedEmph = try XCTUnwrap(flatCells.first(where: { $0.string.contains("table italic") }))
                let storedEmphRange = (storedEmph.string as NSString).range(of: "table italic")
                XCTAssertNil(
                    storedEmph.attribute(.underlineStyle, at: storedEmphRange.location, effectiveRange: nil),
                    "Stored table contents for TableSheetViewController must not carry thick underline"
                )
            }
        }
        XCTAssertTrue(inspectedStoredContents)
    }

    func testInlineDecorationPreservesMonospaceAndHeadingFontUnderEmphasis() throws {
        let view = FairyMarkdownStreamView()
        view.configure(
            markdown: "## *Heading Italic*\n\nCall *`configure()`* safely.",
            messageID: "msg-mono-heading-italic",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )

        let attributed = view.textLabelView.attributedText
        let fullString = attributed.string as NSString

        let codeRange = fullString.range(of: "configure()")
        XCTAssertNotEqual(codeRange.location, NSNotFound)
        let codeAttrs = attributed.attributes(at: codeRange.location, effectiveRange: nil)
        XCTAssertNil(codeAttrs[.underlineStyle], "Italic inline code must not retain thick underline")
        let codeFont = try XCTUnwrap(codeAttrs[.font] as? UIFont)
        XCTAssertEqual(codeFont.pointSize, 14.0, accuracy: 0.01, "Italic inline code must preserve 14.0pt codeInline size")
        XCTAssertTrue(
            codeFont.fontDescriptor.symbolicTraits.contains(.traitMonoSpace),
            "Italic inline code must preserve monospace font family"
        )
        XCTAssertTrue(
            codeFont.fontDescriptor.symbolicTraits.contains(.traitItalic)
                || codeFont.fontDescriptor.matrix.c > 0.1
                || CTFontGetMatrix(codeFont as CTFont).c > 0.1,
            "Italic inline code must apply italic/oblique slant"
        )

        let headingRange = fullString.range(of: "Heading Italic")
        XCTAssertNotEqual(headingRange.location, NSNotFound)
        let headingAttrs = attributed.attributes(at: headingRange.location, effectiveRange: nil)
        XCTAssertNil(headingAttrs[.underlineStyle], "Italic heading must not retain thick underline")
        let headingFont = try XCTUnwrap(headingAttrs[.font] as? UIFont)
        XCTAssertEqual(headingFont.pointSize, 17.5, accuracy: 0.01, "Italic heading must preserve 17.5pt title size")
        XCTAssertTrue(
            headingFont.fontDescriptor.symbolicTraits.contains(.traitItalic)
                || headingFont.fontDescriptor.matrix.c > 0.1
                || CTFontGetMatrix(headingFont as CTFont).c > 0.1,
            "Italic heading must apply italic/oblique slant"
        )
    }

    func testSwipeReplyYieldsToWideCodeAndTableScrollViewsAndSelectionWhileEditMenuOffersCopyAndQuote() throws {
        let wideCodeLine = String(repeating: "let longIdentifier = 42; ", count: 6)
        let markdown = """
        Regular prose paragraph that supports swipe to reply.

        ```swift
        \(wideCodeLine)
        ```

        | Column One Wide | Column Two Wide | Column Three Wide | Column Four Wide | Column Five Wide |
        | :--- | :--- | :--- | :--- | :--- |
        | Value Alpha 12345 | Value Beta 67890 | Value Gamma 11111 | Value Delta 22222 | Value Epsilon 33333 |
        """

        let cellContainer = UIView(frame: CGRect(x: 0, y: 0, width: 260, height: 600))
        let streamView = FairyMarkdownStreamView()
        var quoteTriggered = false
        streamView.onQuoteReply = { quoteTriggered = true }
        streamView.frame = cellContainer.bounds
        cellContainer.addSubview(streamView)

        streamView.configure(
            markdown: markdown,
            messageID: "msg-gestures-1",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let measured = streamView.boundingSize(for: 260)
        streamView.frame = CGRect(origin: .zero, size: CGSize(width: 260, height: ceil(measured.height)))
        streamView.layoutIfNeeded()

        // Normal prose allows swipe-to-reply.
        XCTAssertFalse(
            SwipeReplyGesturePolicy.shouldBlockSwipe(for: streamView.textLabelView, in: cellContainer),
            "Normal prose must allow SwipeReplyOverlay"
        )

        // Wide code block and wide table horizontal scroll views must block swipe-to-reply.
        func findHorizontalScrollViews(in root: UIView) -> [UIScrollView] {
            var found: [UIScrollView] = []
            for sub in root.subviews {
                if let sv = sub as? UIScrollView, sv.isScrollEnabled, sv.contentSize.width > sv.bounds.width + 1 {
                    found.append(sv)
                }
                found.append(contentsOf: findHorizontalScrollViews(in: sub))
            }
            return found
        }

        let wideScrollers = findHorizontalScrollViews(in: streamView)
        XCTAssertGreaterThanOrEqual(wideScrollers.count, 2, "Expected horizontally scrollable CodeView and TableView scrollers")
        for scroller in wideScrollers {
            XCTAssertTrue(
                SwipeReplyGesturePolicy.shouldBlockSwipe(for: scroller, in: cellContainer),
                "Wide horizontal UIScrollView must block SwipeReplyOverlay"
            )
            if let child = scroller.subviews.first {
                XCTAssertTrue(
                    SwipeReplyGesturePolicy.shouldBlockSwipe(for: child, in: cellContainer),
                    "Touches inside wide code/table children must block SwipeReplyOverlay"
                )
            }
        }

        // Active text selection and selection handle touches must block swipe-to-reply.
        let handle = SelectionHandle(kind: .start)
        cellContainer.addSubview(handle)
        XCTAssertTrue(SwipeReplyGesturePolicy.shouldBlockSwipe(for: handle, in: cellContainer))
        handle.removeFromSuperview()

        streamView.textLabelView.selectionRange = NSRange(location: 0, length: 7)
        XCTAssertTrue(
            SwipeReplyGesturePolicy.shouldBlockSwipe(for: streamView.textLabelView, in: cellContainer),
            "Active text selection must block SwipeReplyOverlay"
        )
        streamView.textLabelView.selectionRange = nil

        // Native Litext edit menu must include localized Copy and Quote Reply actions and deduplicate system Copy.
        let systemCopy = UICommand(
            title: "Copy",
            action: #selector(UIResponderStandardEditActions.copy(_:))
        )
        let menu = try XCTUnwrap(
            streamView.textLabelView(
                streamView.textLabelView,
                editMenuForSelection: NSRange(location: 0, length: 7),
                suggestedActions: [systemCopy]
            )
        )
        let actions = menu.children.compactMap { $0 as? UIAction }
        let localeCode = FairyLanguageStore.shared.resolvedBundleCode
        let expectedCopyTitle = FairyL10n.string("common.copy", locale: localeCode)
        let expectedQuoteTitle = FairyL10n.string("chat.action.quote", locale: localeCode)

        XCTAssertEqual(actions.filter { $0.title == expectedCopyTitle }.count, 1)
        XCTAssertEqual(actions.filter { $0.title == expectedQuoteTitle }.count, 1)
        XCTAssertFalse(
            menu.children.contains(where: { ($0 as? UICommand)?.action == #selector(UIResponderStandardEditActions.copy(_:)) }),
            "Duplicate system copy command must be filtered out"
        )
        XCTAssertFalse(quoteTriggered)
        streamView.onQuoteReply?()
        XCTAssertTrue(quoteTriggered)
    }

    func testStreamingFinalChunkPreservesFadeInAndCellReuseCancelsWithoutFlushingOldMessage() async {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 320, height: 480))
        let view = FairyMarkdownStreamView()
        view.reduceMotionProvider = { false }
        view.frame = CGRect(x: 0, y: 0, width: 320, height: 240)
        window.addSubview(view)
        window.makeKeyAndVisible()

        // 1. Streaming -> final chunk with new text (`isStreaming: false`) must NOT break fade-in with immediate replace.
        view.configure(
            markdown: "Initial streamed text",
            messageID: "msg-stream-end",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertTrue(view.isStreaming)

        // Rapid second chunk puts streamScheduler into cooldown, followed immediately by final chunk (`isStreaming: false`).
        view.configure(
            markdown: "Initial streamed text plus mid chunk",
            messageID: "msg-stream-end",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        view.configure(
            markdown: "Initial streamed text plus mid chunk and final tail.",
            messageID: "msg-stream-end",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        // Must stay in streaming fade-in guard until final coalesced delivery/animation completes.
        XCTAssertTrue(view.finishesStreamWhenStill || view.lastAppliedAnimated)

        try? await Task.sleep(nanoseconds: 650_000_000)
        XCTAssertTrue(view.textLabelView.attributedText.string.contains("final tail."))
        XCTAssertTrue(view.lastAppliedAnimated, "Final streamed chunk must be delivered via animated stream path")
        XCTAssertFalse(view.isStreaming, "Stream must settle cleanly once final fade-in finishes")
        XCTAssertFalse(view.finishesStreamWhenStill)

        // 2. Cell reuse: streaming msg-A with a pending coalesced chunk recycled to historical msg-B
        // must cancel msg-A without ever flushing it.
        view.configure(
            markdown: "Old message A chunk 1",
            messageID: "msg-A",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        // Trigger a second chunk immediately so streamScheduler holds a pending chunk for msg-A.
        view.configure(
            markdown: "Old message A chunk 1 + pending stale chunk 2",
            messageID: "msg-A",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        let appliesBeforeReuse = view.documentApplyCount

        view.configure(
            markdown: "Historical message B settled content",
            messageID: "msg-B",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )

        XCTAssertEqual(
            view.documentApplyCount,
            appliesBeforeReuse + 1,
            "Recycling cell from streaming msg-A to historical msg-B must apply strictly msg-B without flushing msg-A"
        )
        XCTAssertEqual(view.streamIdentity, AnyHashable("msg-B"))
        XCTAssertFalse(view.isStreaming)
        XCTAssertTrue(view.textLabelView.attributedText.string.contains("Historical message B"))
        XCTAssertFalse(view.textLabelView.attributedText.string.contains("Old message A"))

        // Wait past cooldown to verify cancelled msg-A timer never fires late.
        try? await Task.sleep(nanoseconds: 200_000_000)
        XCTAssertEqual(view.documentApplyCount, appliesBeforeReuse + 1)
        XCTAssertTrue(view.textLabelView.attributedText.string.contains("Historical message B"))
    }

    func testMarkdownCacheBypassesStreamingAndClearAllPurgesCodeHighlighter() {
        let isolatedCache = FairyMarkdownCache(capacity: 16)
        for idx in 0 ..< 16 {
            _ = isolatedCache.parseResult(for: "Settled message \(idx)", isStreaming: false)
        }
        XCTAssertEqual(isolatedCache.count, 16)

        let hitsBeforeStreaming = isolatedCache.hits
        for step in 0 ..< 40 {
            _ = isolatedCache.parseResult(for: "Streaming delta \(step)", isStreaming: true)
        }
        XCTAssertEqual(isolatedCache.count, 16, "Streaming parses must bypass the historical LRU cache")

        // Every single historical message must still hit without eviction.
        for idx in 0 ..< 16 {
            _ = isolatedCache.parseResult(for: "Settled message \(idx)", isStreaming: false)
        }
        XCTAssertEqual(isolatedCache.hits, hitsBeforeStreaming + 16)

        // Verify CodeHighlighter.current.renderCache is purged alongside FairyMarkdownCache.shared.clearAll().
        _ = CodeHighlighter.current.highlight(key: nil, content: "let x = 1", language: "swift")
        XCTAssertFalse(CodeHighlighter.current.renderCache.isEmpty)
        FairyMarkdownCache.shared.clearAll()
        XCTAssertTrue(CodeHighlighter.current.renderCache.isEmpty)
    }

    func testResolvedSizeHandlesNilInfinityZeroAndFiniteProposals() {
        let proseView = FairyMarkdownStreamView()
        proseView.configure(
            markdown: "Short reply.",
            messageID: "msg-size-prose",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )

        XCTAssertEqual(
            FairyMarkdownStreamView.resolvedSize(proposal: ProposedViewSize(width: 0, height: nil), maxWidth: 320, uiView: proseView),
            .zero
        )
        let nilSize = FairyMarkdownStreamView.resolvedSize(proposal: ProposedViewSize(width: nil, height: nil), maxWidth: 320, uiView: proseView)
        let infSize = FairyMarkdownStreamView.resolvedSize(proposal: ProposedViewSize(width: .infinity, height: .infinity), maxWidth: 320, uiView: proseView)
        let finiteSize = FairyMarkdownStreamView.resolvedSize(proposal: ProposedViewSize(width: 220, height: nil), maxWidth: 320, uiView: proseView)

        XCTAssertTrue(nilSize.width.isFinite && nilSize.height.isFinite)
        XCTAssertGreaterThan(nilSize.width, 0)
        XCTAssertLessThan(nilSize.width, 320, "Short prose should fit compact width")
        XCTAssertEqual(nilSize, infSize)
        XCTAssertLessThanOrEqual(finiteSize.width, 220)
        XCTAssertGreaterThan(finiteSize.height, 0)

        let codeView = FairyMarkdownStreamView()
        codeView.configure(
            markdown: "```swift\nlet a = 1\n```",
            messageID: "msg-size-code",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let codeSize = FairyMarkdownStreamView.resolvedSize(proposal: ProposedViewSize(width: 260, height: nil), maxWidth: 320, uiView: codeView)
        XCTAssertEqual(codeSize.width, 260, accuracy: 0.01, "Full-width code block must expand to proposed width")
        XCTAssertGreaterThan(codeSize.height, 40)
    }

    func testReduceMotionDisablesFadeAnimatorAndContextFadeDuration() {
        let view = FairyMarkdownStreamView()

        // Enable Reduce Motion -> LTXFadeInAnimator and contextViewFadeDuration must be turned off.
        view.reduceMotionProvider = { true }
        XCTAssertNil(view.animator, "Reduce Motion must disable LTXFadeInAnimator")
        XCTAssertEqual(view.contextViewFadeDuration, 0, accuracy: 0.0001)

        view.configure(
            markdown: "Streaming with Reduce Motion enabled.",
            messageID: "msg-rm-1",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertFalse(view.isStreaming, "Streaming fade-in must remain off when Reduce Motion is enabled")
        XCTAssertTrue(view.textLabelView.attributedText.string.contains("Reduce Motion"))

        // Disable Reduce Motion -> animator and contextViewFadeDuration restore, while historical stays immediate.
        view.reduceMotionProvider = { false }
        XCTAssertTrue(view.animator is LTXFadeInAnimator)
        XCTAssertEqual(view.contextViewFadeDuration, FairyMarkdownStreamView.revealDuration, accuracy: 0.0001)

        view.configure(
            markdown: "Historical message always uses setContentImmediately.",
            messageID: "msg-history-rm",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertFalse(view.isStreaming)
        XCTAssertTrue(view.textLabelView.attributedText.string.contains("Historical message"))
    }

    // MARK: - 4. Safe Link Allowlist Policy

    func testSafeLinkPolicyAllowsWhitelistedSchemesAndBlocksDangerousSchemes() {
        let allowed = [
            "https://fairy.eloxt.cn/docs",
            "http://example.com/path?q=1",
            "mailto:support@fairy.app",
            "tel:+15550199",
            "fairy://bot/bot-123",
            "\"https://example.com/quoted\"",
            "  HTTPS://EXAMPLE.COM/UPPER  ",
        ]
        for raw in allowed {
            XCTAssertTrue(FairyMarkdownLinkPolicy.isAllowed(raw), "Expected safe link to be allowed: \(raw)")
            XCTAssertNotNil(FairyMarkdownLinkPolicy.safeURL(for: raw), "Expected valid URL for: \(raw)")
        }

        let blocked = [
            "javascript:alert(1)",
            "JAVASCRIPT:alert(document.cookie)",
            "java\tscript:alert(1)",
            "java\nscript:alert(1)",
            "data:text/html,<script>alert(1)</script>",
            "DATA:text/plain;base64,SGVsbG8=",
            "vbscript:msgbox(1)",
            "file:///etc/passwd",
            "file://localhost/Users/test/.ssh/id_rsa",
            "itms-services://?action=download-manifest",
            "smb://192.168.1.1/share",
            "https://",
            "",
            "   ",
            "/relative/path/without/scheme",
        ]
        for raw in blocked {
            XCTAssertFalse(FairyMarkdownLinkPolicy.isAllowed(raw), "Dangerous or unsupported link must be blocked: \(raw)")
            XCTAssertNil(FairyMarkdownLinkPolicy.safeURL(for: raw), "Dangerous link must yield nil URL: \(raw)")
        }
    }

    func testMarkdownStreamViewLinkHandlerBlocksUnsafeAndOpensSafePayloads() throws {
        let streamView = FairyMarkdownStreamView()
        var openedURLs: [URL] = []
        streamView.onOpenSafeURL = { url in
            openedURLs.append(url)
        }

        let handler = try XCTUnwrap(streamView.linkHandler)
        handler(.string("javascript:alert(1)"), NSRange(location: 0, length: 4), .zero)
        handler(.string("data:text/html,<b>x</b>"), NSRange(location: 0, length: 4), .zero)
        handler(.string("vbscript:msgbox(1)"), NSRange(location: 0, length: 4), .zero)
        handler(.url(URL(string: "file:///etc/passwd")!), NSRange(location: 0, length: 4), .zero)
        XCTAssertTrue(openedURLs.isEmpty, "Blocked schemes must never trigger URL opening")

        handler(.string("https://fairy.eloxt.cn/guide"), NSRange(location: 0, length: 4), .zero)
        handler(.url(URL(string: "fairy://bot/abc")!), NSRange(location: 0, length: 4), .zero)
        XCTAssertEqual(openedURLs.map(\.absoluteString), [
            "https://fairy.eloxt.cn/guide",
            "fairy://bot/abc",
        ])
    }

    // MARK: - 5. MarkdownStreamView Rendering, Streaming Identity, TiledDrawing & Measurement

    func testStreamViewHistoryAndStreamingLifecycleTiledDrawingAndMeasurement() async {
        let view = FairyMarkdownStreamView()

        XCTAssertNotNil(view.textLabelView.tiledDrawing)
        XCTAssertEqual(view.textLabelView.tiledDrawing?.threshold, 4096)

        let historyMarkdown = """
        # Architecture Overview

        Here is inline math $E = mc^2$ and a block equation:

        $$
        \\nabla \\cdot \\mathbf{E} = \\frac{\\rho}{\\varepsilon_0}
        $$

        ```swift
        func greet(_ name: String) -> String { "Hello, \\(name)" }
        ```

        | Component | Status |
        | :--- | ---: |
        | MarkdownView | Ready |
        | Litext | Ready |
        """
        view.configure(
            markdown: historyMarkdown,
            messageID: "msg-history-1",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertEqual(view.streamIdentity, AnyHashable("msg-history-1"))
        XCTAssertFalse(view.isStreaming)
        XCTAssertTrue(view.hasFullWidthBlock)

        let richSize = view.boundingSize(for: 320)
        XCTAssertGreaterThan(richSize.width, 0)
        XCTAssertGreaterThan(richSize.height, 80)
        XCTAssertTrue(richSize.width.isFinite && richSize.height.isFinite)

        let streamView = FairyMarkdownStreamView()
        streamView.reduceMotionProvider = { false }
        streamView.configure(
            markdown: "Streaming chunk 1",
            messageID: "msg-stream-2",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertEqual(streamView.streamIdentity, AnyHashable("msg-stream-2"))
        XCTAssertTrue(streamView.isStreaming)
        XCTAssertFalse(streamView.hasFullWidthBlock)

        streamView.configure(
            markdown: "Streaming chunk 1 and chunk 2 with **bold** and `code`.",
            messageID: "msg-stream-2",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        let streamedSize = streamView.boundingSize(for: 320)
        XCTAssertGreaterThan(streamedSize.width, 0)
        XCTAssertGreaterThan(streamedSize.height, 0)

        streamView.configure(
            markdown: "Streaming chunk 1 and chunk 2 with **bold** and `code`.\n\nFinal paragraph.",
            messageID: "msg-stream-2",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        // Wait for coalesced final stream delivery to settle cleanly without cutting fade-in.
        try? await Task.sleep(nanoseconds: 250_000_000)
        XCTAssertFalse(streamView.isStreaming)
        XCTAssertFalse(streamView.finishesStreamWhenStill)
        let settledSize = streamView.boundingSize(for: 320)
        XCTAssertGreaterThan(settledSize.height, streamedSize.height)
    }

    func testStreamViewMeasuresSuperLongDocumentOver4096ptWithTiledDrawing() {
        let view = FairyMarkdownStreamView()
        XCTAssertNotNil(view.textLabelView.tiledDrawing)

        let paragraphs = (1...140).map { idx in
            "Paragraph \(idx): Fairy renders long technical responses using Litext CoreText tiled drawing so memory stays strictly bounded even beyond 4096 points."
        }.joined(separator: "\n\n")

        view.configure(
            markdown: paragraphs,
            messageID: "msg-long-4096",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let size = view.boundingSize(for: 300)
        XCTAssertGreaterThan(size.height, 4096, "Super-long document must exceed 4096pt tiledDrawing threshold")
        XCTAssertTrue(size.height.isFinite)

        view.frame = CGRect(origin: .zero, size: CGSize(width: 300, height: ceil(size.height)))
        view.layoutIfNeeded()
        view.updateTilesAfterListLayout()
        XCTAssertGreaterThan(view.textLabelView.bounds.height, 4096)
    }

    // MARK: - 6. Standalone Pure-Table Card (Layer 2 AST, Gesture Arbitration & Layout Policy)

    func testIsSingleTableDocumentTracksPureSingleTableMixedTwoTablesAndStreamingHeader() {
        let view = FairyMarkdownStreamView()
        view.reduceMotionProvider = { true }

        // 1. Pure 2-column table -> true
        let pureTwoCol = """
        | Model | Latency |
        | :--- | ---: |
        | Fast | 18ms |
        | Pro | 42ms |
        """
        view.configure(
            markdown: pureTwoCol,
            messageID: "tbl-1",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertTrue(view.isSingleTableDocument)
        XCTAssertTrue(view.hasFullWidthBlock)

        // 2. Pure 1-column piped table -> true
        view.configure(
            markdown: "| Metric |\n| --- |\n| 99.9% |",
            messageID: "tbl-1col",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertTrue(view.isSingleTableDocument)

        // 3. Header + delimiter only (0 body rows) -> true
        view.configure(
            markdown: "| Col A | Col B |\n| --- | --- |",
            messageID: "tbl-header-only",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertTrue(view.isSingleTableDocument)

        // 4. Mixed prose + table -> false
        view.configure(
            markdown: "Summary below:\n\n| A | B |\n| --- | --- |\n| 1 | 2 |",
            messageID: "tbl-mixed",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertFalse(view.isSingleTableDocument)
        XCTAssertTrue(view.hasFullWidthBlock)

        // 5. Two tables -> false
        view.configure(
            markdown: "| A | B |\n| --- | --- |\n| 1 | 2 |\n\n| C | D |\n| --- | --- |\n| 3 | 4 |",
            messageID: "tbl-double",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertFalse(view.isSingleTableDocument)
        XCTAssertTrue(view.hasFullWidthBlock)

        // 6. Streaming lifecycle: 1-line header (false) -> complete table (true) -> trailing prose (false)
        view.configure(
            markdown: "| Feature | Support |",
            messageID: "tbl-stream",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertFalse(view.isSingleTableDocument)

        view.configure(
            markdown: "| Feature | Support |\n| :--- | :--- |\n| Tables | Standalone |",
            messageID: "tbl-stream",
            isStreaming: true,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertTrue(view.isSingleTableDocument)

        view.configure(
            markdown: "| Feature | Support |\n| :--- | :--- |\n| Tables | Standalone |\n\nTrailing note.",
            messageID: "tbl-stream",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        XCTAssertFalse(view.isSingleTableDocument)
    }

    func testPureTableStandaloneCardTitleBarContextMenuAndGestureArbitration() throws {
        let wideTable = """
        | Column Alpha Wide | Column Beta Wide | Column Gamma Wide | Column Delta Wide | Column Epsilon Wide |
        | :--- | :--- | :--- | :--- | :--- |
        | Value 10001 | Value 20002 | Value 30003 | Value 40004 | Value 50005 |
        """

        let cellContainer = UIView(frame: CGRect(x: 0, y: 0, width: 362, height: 300))
        let streamView = FairyMarkdownStreamView()
        var quoteCalled = false
        streamView.onQuoteReply = { quoteCalled = true }
        streamView.frame = cellContainer.bounds
        cellContainer.addSubview(streamView)

        streamView.configure(
            markdown: wideTable,
            messageID: "msg-wide-pure-table",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let cardSize = FairyMarkdownStreamView.resolvedSize(
            proposal: ProposedViewSize(width: 362, height: nil),
            maxWidth: 362,
            uiView: streamView
        )
        XCTAssertEqual(cardSize.width, 362, accuracy: 0.5, "Standalone pure table must expand to full 362pt card width")
        streamView.frame = CGRect(origin: .zero, size: cardSize)
        streamView.layoutIfNeeded()

        XCTAssertTrue(streamView.isSingleTableDocument)
        let tableView = try XCTUnwrap(streamView.embeddedTableViewsForTesting.first)
        let wideScroller = try XCTUnwrap(tableView.subviews.first(where: { $0 is UIScrollView }) as? UIScrollView)
        XCTAssertGreaterThan(wideScroller.contentSize.width, wideScroller.bounds.width + 1, "Wide table must scroll horizontally")

        // Wide table body yields to HorizontalScrollView (no SwipeReply conflict).
        XCTAssertTrue(SwipeReplyGesturePolicy.shouldBlockSwipe(for: wideScroller, in: cellContainer))

        // Non-scrolling title bar context-menu strip sits strictly above scrollView and left of copy/expand controls.
        let strip = try XCTUnwrap(streamView.tableTitleContextMenuViewForTesting)
        let scrollerFrameInStream = tableView.convert(wideScroller.frame, to: streamView)
        XCTAssertLessThanOrEqual(strip.frame.maxY, scrollerFrameInStream.minY + 0.5)
        for control in tableView.subviews.compactMap({ $0 as? UIControl }) where !control.isHidden {
            let controlFrameInStream = tableView.convert(control.frame, to: streamView)
            XCTAssertFalse(
                strip.frame.intersects(controlFrameInStream),
                "Title-bar context strip must never overlap copyControl/expandControl"
            )
        }
        let scrollCellLabels = streamView.embeddedTableCellLabelsForTesting.filter { $0.isDescendant(of: wideScroller) }
        XCTAssertGreaterThanOrEqual(scrollCellLabels.count, 10, "Expected selectable Litext cell labels inside TableView scrollView")
        for cellLabel in scrollCellLabels {
            let cellFrameInStream = cellLabel.convert(cellLabel.bounds, to: streamView)
            XCTAssertFalse(
                strip.frame.intersects(cellFrameInStream),
                "Title-bar context strip must never overlap Litext cell labels inside scrollView"
            )
        }

        // Wide table title bar allows left-swipe-to-reply cleanly (outside horizontal scrollView).
        XCTAssertFalse(SwipeReplyGesturePolicy.shouldBlockSwipe(for: strip, in: cellContainer))

        // Long-press context menu on title bar exposes localized Copy and Quote Reply actions.
        let menu = try XCTUnwrap(streamView.tableTitleContextMenuForTesting())
        let actions = menu.children.compactMap { $0 as? UIAction }
        let localeCode = FairyLanguageStore.shared.resolvedBundleCode
        XCTAssertTrue(actions.contains(where: { $0.title == FairyL10n.string("common.copy", locale: localeCode) }))
        XCTAssertTrue(actions.contains(where: { $0.title == FairyL10n.string("chat.action.quote", locale: localeCode) }))
        XCTAssertFalse(quoteCalled)
        streamView.onQuoteReply?()
        XCTAssertTrue(quoteCalled)

        // Narrow pure table fits horizontally -> left-swipe-to-reply works across the entire table.
        streamView.configure(
            markdown: "| A | B |\n| --- | --- |\n| 1 | 2 |",
            messageID: "msg-narrow-pure-table",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let narrowSize = FairyMarkdownStreamView.resolvedSize(
            proposal: ProposedViewSize(width: 362, height: nil),
            maxWidth: 362,
            uiView: streamView
        )
        streamView.frame = CGRect(origin: .zero, size: narrowSize)
        streamView.layoutIfNeeded()
        let narrowTable = try XCTUnwrap(streamView.embeddedTableViewsForTesting.first)
        let narrowScroller = try XCTUnwrap(narrowTable.subviews.first(where: { $0 is UIScrollView }) as? UIScrollView)
        XCTAssertLessThanOrEqual(narrowScroller.contentSize.width, narrowScroller.bounds.width + 1)
        XCTAssertFalse(SwipeReplyGesturePolicy.shouldBlockSwipe(for: narrowScroller, in: cellContainer))

        // Mixed prose + table disables the pure-table title-bar overlay cleanly.
        streamView.configure(
            markdown: "Intro prose\n\n| A | B |\n| --- | --- |\n| 1 | 2 |",
            messageID: "msg-mixed-no-strip",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        streamView.layoutIfNeeded()
        XCTAssertFalse(streamView.isSingleTableDocument)
        XCTAssertNil(streamView.tableTitleContextMenuViewForTesting)
    }

    func testChatMessageRowViewPureTableCardLayoutPolicyAndProtectionGuards() throws {
        let pureTableMD = """
        | Item | Cost |
        | :--- | ---: |
        | Storage | $10 |
        | Compute | $25 |
        """
        let mixedMD = "Breakdown:\n\n\(pureTableMD)"
        let doubleTableMD = "\(pureTableMD)\n\n| Region | Status |\n| --- | --- |\n| US | OK |"
        let partialHeaderMD = "| Item | Cost |"

        let basePureMsg = MessageDTO(
            id: "m-pure",
            botID: "b1",
            userID: "u1",
            seq: 1,
            role: .assistant,
            content: pureTableMD
        )

        // iPhone 390pt -> availableWidth = 362pt: pure table widens to 362pt with bubble chrome & trailing spacer stripped.
        let phonePure = AssistantBubbleLayoutPolicy.resolve(
            message: basePureMsg,
            displayContent: pureTableMD,
            availableWidth: 362
        )
        XCTAssertTrue(phonePure.isPureTableCard)
        XCTAssertFalse(phonePure.usesBubbleChrome)
        XCTAssertFalse(phonePure.usesTrailingSpacer)
        XCTAssertEqual(phonePure.markdownMaxWidth, 362, accuracy: 0.01)

        // iPad 740pt -> capped at 560pt.
        let padPure = AssistantBubbleLayoutPolicy.resolve(
            message: basePureMsg,
            displayContent: pureTableMD,
            availableWidth: 740
        )
        XCTAssertTrue(padPure.isPureTableCard)
        XCTAssertEqual(padPure.markdownMaxWidth, 560, accuracy: 0.01)

        // Mixed prose + table stays in standard gray bubble (bubbleMaxWidth = 362 * 0.90 = 325.8, inner = 299.8).
        let mixedLayout = AssistantBubbleLayoutPolicy.resolve(
            message: basePureMsg,
            displayContent: mixedMD,
            availableWidth: 362
        )
        XCTAssertFalse(mixedLayout.isPureTableCard)
        XCTAssertTrue(mixedLayout.usesBubbleChrome)
        XCTAssertTrue(mixedLayout.usesTrailingSpacer)
        XCTAssertEqual(mixedLayout.markdownMaxWidth, 362 * 0.90 - 26, accuracy: 0.01)
        XCTAssertGreaterThan(phonePure.markdownMaxWidth, mixedLayout.markdownMaxWidth + 60)

        // Two tables stay in standard gray bubble.
        let doubleLayout = AssistantBubbleLayoutPolicy.resolve(
            message: basePureMsg,
            displayContent: doubleTableMD,
            availableWidth: 362
        )
        XCTAssertFalse(doubleLayout.isPureTableCard)
        XCTAssertTrue(doubleLayout.usesBubbleChrome)

        // Streaming partial 1-line header stays in standard gray bubble.
        let partialLayout = AssistantBubbleLayoutPolicy.resolve(
            message: basePureMsg,
            displayContent: partialHeaderMD,
            availableWidth: 362
        )
        XCTAssertFalse(partialLayout.isPureTableCard)
        XCTAssertTrue(partialLayout.usesBubbleChrome)

        // Guard 1: Pure table with quote reply preview MUST retain standard gray bubble.
        let quotedTableMsg = MessageDTO(
            id: "m-quoted",
            botID: "b1",
            userID: "u1",
            seq: 2,
            role: .assistant,
            content: pureTableMD,
            replyToPreview: QuoteReplyPreviewDTO(messageID: "m0", seq: 0, role: .user, snippet: "Show costs")
        )
        let quotedLayout = AssistantBubbleLayoutPolicy.resolve(
            message: quotedTableMsg,
            displayContent: pureTableMD,
            availableWidth: 362
        )
        XCTAssertFalse(quotedLayout.isPureTableCard)
        XCTAssertTrue(quotedLayout.usesBubbleChrome)

        // Guard 2: Pure table with attachments MUST retain standard gray bubble.
        let attachedTableMsg = MessageDTO(
            id: "m-attached",
            botID: "b1",
            userID: "u1",
            seq: 3,
            role: .assistant,
            content: pureTableMD,
            attachments: [
                AttachmentDTO(
                    id: "att-1",
                    botID: "b1",
                    kind: .document,
                    filename: "report.pdf",
                    mimeType: "application/pdf",
                    sizeBytes: 1024,
                    contentURL: "/v1/attachments/att-1/content",
                    status: .attached
                ),
            ]
        )
        let attachedLayout = AssistantBubbleLayoutPolicy.resolve(
            message: attachedTableMsg,
            displayContent: pureTableMD,
            availableWidth: 362
        )
        XCTAssertFalse(attachedLayout.isPureTableCard)
        XCTAssertTrue(attachedLayout.usesBubbleChrome)

        // End-to-end SwiftUI host check: pure table ChatMessageRowView widens FairyMarkdownStreamView past standard bubble width.
        let bot = BotDTO(id: "b1", userID: "u1", name: "Fairy", unreadCount: 0)
        let draftStore = QuestionDraftStore()

        func hostAndFindStreamView(for message: MessageDTO) -> FairyMarkdownStreamView? {
            let keyed = KeyedMessage(id: message.id, message: message, displayContent: message.content)
            let row = ChatMessageRowView(
                bot: bot,
                keyed: keyed,
                showTimestamp: false,
                groupPosition: .middle,
                availableWidth: 362,
                draftStore: draftStore,
                apiClient: nil,
                onQuoteReply: {},
                onRetryFailed: {},
                onDecideApproval: { _, _, _ in nil },
                onSubmitQuestion: { _, _ in nil },
                onSummaryAction: { _ in },
                onOpenImageLightbox: { _, _ in }
            )
            let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 600))
            let host = UIHostingController(rootView: row)
            window.rootViewController = host
            window.makeKeyAndVisible()
            host.view.frame = CGRect(x: 0, y: 0, width: 390, height: 400)
            host.view.setNeedsLayout()
            host.view.layoutIfNeeded()

            func findStream(in view: UIView) -> FairyMarkdownStreamView? {
                if let stream = view as? FairyMarkdownStreamView { return stream }
                for sub in view.subviews {
                    if let found = findStream(in: sub) { return found }
                }
                return nil
            }
            return findStream(in: host.view)
        }

        let pureStream = try XCTUnwrap(hostAndFindStreamView(for: basePureMsg))
        XCTAssertTrue(pureStream.isSingleTableDocument)
        XCTAssertEqual(pureStream.bounds.width, 362, accuracy: 2.0, "Hosted pure-table ChatMessageRowView must render full 362pt card width")

        let mixedMsg = MessageDTO(
            id: "m-mixed",
            botID: "b1",
            userID: "u1",
            seq: 4,
            role: .assistant,
            content: mixedMD
        )
        let mixedStream = try XCTUnwrap(hostAndFindStreamView(for: mixedMsg))
        XCTAssertFalse(mixedStream.isSingleTableDocument)
        XCTAssertLessThanOrEqual(mixedStream.bounds.width, 302.0, "Hosted mixed prose+table row must stay within standard bubble inner width")
    }

    func testPureTableReuseFromDoubleTableAndPlainTextAlignsActiveTitleBarStrip() throws {
        let container = UIView(frame: CGRect(x: 0, y: 0, width: 362, height: 420))
        let streamView = FairyMarkdownStreamView()
        streamView.reduceMotionProvider = { true }
        streamView.onQuoteReply = {}
        streamView.frame = CGRect(x: 0, y: 0, width: 362, height: 300)
        container.addSubview(streamView)

        let doubleTables = """
        | First A | First B |
        | --- | --- |
        | 1 | 2 |

        | Second A | Second B |
        | --- | --- |
        | 3 | 4 |
        """
        let singleTable = """
        | Region | P50 | P99 |
        | :--- | ---: | ---: |
        | us-west-2 | 18ms | 42ms |
        | eu-central-1 | 24ms | 57ms |
        """

        // 1. Two tables -> 2 mounted visible tables, title-bar strip disabled.
        streamView.configure(
            markdown: doubleTables,
            messageID: "msg-r2-double",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let doubleSize = FairyMarkdownStreamView.resolvedSize(
            proposal: ProposedViewSize(width: 362, height: nil),
            maxWidth: 362,
            uiView: streamView
        )
        streamView.frame = CGRect(origin: .zero, size: doubleSize)
        streamView.layoutIfNeeded()
        XCTAssertFalse(streamView.isSingleTableDocument)
        XCTAssertEqual(streamView.embeddedTableViewsForTesting.count, 2)
        for tv in streamView.embeddedTableViewsForTesting {
            XCTAssertTrue(tv.superview === streamView)
            XCTAssertFalse(tv.isHidden)
        }
        XCTAssertNil(streamView.tableTitleContextMenuViewForTesting)

        // 2. Reuse for plain text -> 0 mounted visible tables (stashed pool views excluded), strip hidden.
        streamView.configure(
            markdown: "Plain text message after double tables.",
            messageID: "msg-r2-plain",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let plainSize = FairyMarkdownStreamView.resolvedSize(
            proposal: ProposedViewSize(width: 362, height: nil),
            maxWidth: 362,
            uiView: streamView
        )
        streamView.frame = CGRect(origin: .zero, size: plainSize)
        streamView.layoutIfNeeded()
        XCTAssertFalse(streamView.isSingleTableDocument)
        XCTAssertTrue(streamView.embeddedTableViewsForTesting.isEmpty, "Stashed pool TableViews must never appear in embeddedTableViewsForTesting")
        XCTAssertNil(streamView.tableTitleContextMenuViewForTesting)

        // 3. Reuse for pure single table -> strictly 1 mounted visible TableView, strip frame matches its exact title bar.
        streamView.configure(
            markdown: singleTable,
            messageID: "msg-r2-single",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let singleSize = FairyMarkdownStreamView.resolvedSize(
            proposal: ProposedViewSize(width: 362, height: nil),
            maxWidth: 362,
            uiView: streamView
        )
        streamView.frame = CGRect(origin: .zero, size: singleSize)
        streamView.layoutIfNeeded()

        XCTAssertTrue(streamView.isSingleTableDocument)
        let activeTables = streamView.embeddedTableViewsForTesting
        XCTAssertEqual(activeTables.count, 1, "Reused single table must report exactly 1 mounted visible TableView")
        let activeTable = try XCTUnwrap(activeTables.first)
        XCTAssertTrue(activeTable.superview === streamView)
        XCTAssertFalse(activeTable.isHidden)

        let activeScroller = try XCTUnwrap(activeTable.subviews.first(where: { $0 is UIScrollView }) as? UIScrollView)
        let strip = try XCTUnwrap(streamView.tableTitleContextMenuViewForTesting)
        let controlsMinX = activeTable.subviews
            .compactMap { $0 as? UIControl }
            .filter { !$0.isHidden }
            .map(\.frame.minX)
            .min() ?? activeTable.bounds.width
        let expectedLocalTitleRect = CGRect(x: 0, y: 0, width: max(0, controlsMinX - 4), height: activeScroller.frame.minY)
        let expectedFrameInStream = activeTable.convert(expectedLocalTitleRect, to: streamView)

        XCTAssertEqual(strip.frame.minX, expectedFrameInStream.minX, accuracy: 0.5)
        XCTAssertEqual(strip.frame.minY, expectedFrameInStream.minY, accuracy: 0.5)
        XCTAssertEqual(strip.frame.width, expectedFrameInStream.width, accuracy: 0.5)
        XCTAssertEqual(strip.frame.height, expectedFrameInStream.height, accuracy: 0.5)
    }

    func testPureTableQuoteReplyClosureHotUpdatesWithoutReconfigureAndReleasesOnPlainTextReuse() throws {
        final class ClosureSentinel {}

        let streamView = FairyMarkdownStreamView()
        streamView.reduceMotionProvider = { true }

        let pureTable = """
        | Key | Value |
        | --- | --- |
        | Mode | Standalone |
        """
        let localeCode = FairyLanguageStore.shared.resolvedBundleCode
        let quoteTitle = FairyL10n.string("chat.action.quote", locale: localeCode)

        var oldCalls = 0
        var newCalls = 0
        weak var weakOldSentinel: ClosureSentinel?
        weak var weakNewSentinel: ClosureSentinel?

        do {
            let oldSentinel = ClosureSentinel()
            weakOldSentinel = oldSentinel
            streamView.onQuoteReply = {
                _ = oldSentinel
                oldCalls += 1
            }
        }

        streamView.configure(
            markdown: pureTable,
            messageID: "msg-r2-closure",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        let cardSize = FairyMarkdownStreamView.resolvedSize(
            proposal: ProposedViewSize(width: 340, height: nil),
            maxWidth: 340,
            uiView: streamView
        )
        streamView.frame = CGRect(origin: .zero, size: cardSize)
        streamView.layoutIfNeeded()

        try autoreleasepool {
            let initialMenu = try XCTUnwrap(streamView.tableTitleContextMenuForTesting())
            let initialQuoteAction = try XCTUnwrap(
                initialMenu.children.compactMap { $0 as? UIAction }.first(where: { $0.title == quoteTitle })
            )
            initialQuoteAction.performWithSender(nil, target: nil)
        }
        XCTAssertEqual(oldCalls, 1)
        XCTAssertEqual(newCalls, 0)

        // Metadata-only update: mutate ONLY streamView.onQuoteReply without changing markdown/bounds or calling configure.
        do {
            let newSentinel = ClosureSentinel()
            weakNewSentinel = newSentinel
            streamView.onQuoteReply = {
                _ = newSentinel
                newCalls += 1
            }
        }
        // Old closure must be released immediately (not retained by TableTitleContextMenuHitView).
        XCTAssertNil(weakOldSentinel, "Replacing onQuoteReply must release the previous table closure immediately")

        try autoreleasepool {
            let updatedMenu = try XCTUnwrap(streamView.tableTitleContextMenuForTesting())
            let updatedQuoteAction = try XCTUnwrap(
                updatedMenu.children.compactMap { $0 as? UIAction }.first(where: { $0.title == quoteTitle })
            )
            updatedQuoteAction.performWithSender(nil, target: nil)
        }
        XCTAssertEqual(oldCalls, 1, "Context menu must NOT fire stale previous onQuoteReply closure")
        XCTAssertEqual(newCalls, 1, "Context menu must dynamically invoke updated onQuoteReply closure")

        // Reuse as plain text and clear external callback -> hidden strip must neither retain old closure nor accept hits.
        streamView.onQuoteReply = nil
        streamView.configure(
            markdown: "Reused as plain prose.",
            messageID: "msg-r2-closure-plain",
            isStreaming: false,
            theme: FairyIOSMarkdownTheme.default
        )
        streamView.layoutIfNeeded()

        XCTAssertFalse(streamView.isSingleTableDocument)
        XCTAssertNil(streamView.tableTitleContextMenuViewForTesting)
        XCTAssertNil(streamView.tableTitleContextMenuForTesting())
        XCTAssertNil(weakNewSentinel, "Hidden TableTitleContextMenuHitView must not retain previous table's onQuoteReply closure")

        if let rawStrip = streamView.rawTableTitleContextMenuViewForTesting {
            XCTAssertTrue(rawStrip.isHidden)
            XCTAssertFalse(rawStrip.isUserInteractionEnabled)
            XCTAssertEqual(rawStrip.frame, .zero)
            XCTAssertNil(rawStrip.hitTest(CGPoint(x: 10, y: 10), with: nil))
        }
    }
}
