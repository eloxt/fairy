import FairyCore
import Litext
import LitextAnimation
import MarkdownParser
import MarkdownView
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
        let markdown = "Inline `$E=mc^2$` and quoted:\n\n> `$x^2$`"
        let result = FairyMarkdownParser.parse(markdown)
        let repaired = result.documentByRepairingInlineMathPlaceholders()

        var leakedCodePlaceholders = 0
        func scan(block: MarkdownBlockNode) {
            switch block {
            case let .paragraph(inlines), let .heading(_, inlines):
                for inline in inlines {
                    if case let .code(text) = inline,
                       MarkdownParser.typeForReplacementText(text) == .math {
                        leakedCodePlaceholders += 1
                    }
                }
            case let .blockquote(children):
                children.forEach(scan(block:))
            default:
                break
            }
        }
        repaired.forEach(scan(block:))
        XCTAssertEqual(leakedCodePlaceholders, 0)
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

        // Exact iOS Font sizes & traits
        XCTAssertEqual(theme.fonts.body.pointSize, 15.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.bold.pointSize, 15.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.italic.pointSize, 15.5, accuracy: 0.01)
        XCTAssertTrue(theme.fonts.italic.fontDescriptor.symbolicTraits.contains(.traitItalic))
        XCTAssertEqual(theme.fonts.title.pointSize, 17.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.largeTitle.pointSize, 19.5, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.codeInline.pointSize, 14.0, accuracy: 0.01)
        XCTAssertEqual(theme.fonts.code.pointSize, 13.0, accuracy: 0.01)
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

        // Trigger appearance rebuild via direct handler (traitCollection switch) to Dark mode.
        let beforeRebuilds = view.appearanceRebuildCount
        view.handleAppearanceChange(targetStyle: .dark)
        XCTAssertEqual(view.appearanceRebuildCount, beforeRebuilds + 1)

        let darkMathImage = try XCTUnwrap(
            view.content.rendered.values.first?.image,
            "SwiftMath must rebuild a bitmap for $E = mc^2$ in Dark mode"
        )
        let darkLuminance = try XCTUnwrap(averageInkLuminance(of: darkMathImage))
        XCTAssertGreaterThan(darkLuminance, 0.75, "Dark-mode SwiftMath ink must invert to light (#F2F2F2), got \(darkLuminance)")

        // Verify WindowAppearanceController notification also triggers an appearance rebuild.
        WindowAppearanceController.apply(.light)
        try? await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertGreaterThanOrEqual(view.appearanceRebuildCount, beforeRebuilds + 2)
        let restoredLightImage = try XCTUnwrap(view.content.rendered.values.first?.image)
        let restoredLuminance = try XCTUnwrap(averageInkLuminance(of: restoredLightImage))
        XCTAssertLessThan(restoredLuminance, 0.25, "Switching back to Light via WindowAppearanceController must restore dark ink")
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

    func testStreamViewHistoryAndStreamingLifecycleTiledDrawingAndMeasurement() {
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
        if !streamView.streamLabel.isAnimating {
            XCTAssertFalse(streamView.isStreaming)
            XCTAssertFalse(streamView.finishesStreamWhenStill)
        }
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
}
