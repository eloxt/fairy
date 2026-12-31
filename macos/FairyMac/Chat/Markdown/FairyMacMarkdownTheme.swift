import AppKit
import CoreText
import MarkdownView

/// Pure AppKit `MarkdownTheme` aligned 1:1 with the Fairy macOS V1.0 monochrome design system
/// (`fairy-macos-ui-spec-v1-0.md` Section 3.5).
/// Explicitly overrides every color token (including `selectionBackground`, `highlight`, `emphasis`,
/// code block surfaces, table surfaces, and all 8 syntax tokens) so zero system cobalt blue leaks
/// into `Lakr233/MarkdownView` or `Litext`.
public enum FairyMacMarkdownTheme {
    // MARK: - Monochrome Ink & Surface Tokens

    public static let bodyTextNS: NSColor = FairyTheme.inkPrimaryNS
    public static let linkHighlightTextNS: NSColor = FairyTheme.inkPrimaryNS
    public static let codeTextNS: NSColor = FairyTheme.inkPrimaryNS
    public static let linkUnderlineNS: NSColor = FairyTheme.inkMutedNS

    public static let emphasisUnderlineNS: NSColor = dynamicRGBA(
        name: "markdown.emphasis",
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.32),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.36)
    )

    public static let inlineCodeBackgroundNS: NSColor = FairyTheme.inlineCodeNS
    public static let codeBlockBackgroundNS: NSColor = FairyTheme.codeBlockBgNS
    public static let codeBlockBarBackgroundNS: NSColor = dynamicColor(
        name: "markdown.codeBlockBar",
        light: 0xEAEAEA,
        dark: 0x252525
    )

    public static let selectionBackgroundNS: NSColor = dynamicRGBA(
        name: "markdown.selection",
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.15),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.20)
    )

    public static let linkHighlightBackgroundNS: NSColor = dynamicRGBA(
        name: "markdown.linkHighlight",
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.10),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.14)
    )

    // MARK: - Table Tokens

    public static let tableBorderNS: NSColor = FairyTheme.hairlineDefaultNS
    public static let tableHeaderBackgroundNS: NSColor = dynamicColor(
        name: "markdown.tableHeader",
        light: 0xEFEFEF,
        dark: 0x272727
    )
    public static let tableCellBackgroundNS: NSColor = dynamicColor(
        name: "markdown.tableCell",
        light: 0xFAFAFA,
        dark: 0x1B1B1B
    )
    public static let tableStripeCellBackgroundNS: NSColor = dynamicRGBA(
        name: "markdown.tableStripe",
        light: (0.0, 0.0, 0.0, 0.025),
        dark: (1.0, 1.0, 1.0, 0.03)
    )

    // MARK: - Low-Saturation Syntax Highlighting Palette (8 Tokens)

    public static let syntaxCommentNS: NSColor = dynamicColor(name: "markdown.syntax.comment", light: 0x86868B, dark: 0x7A7A80)
    public static let syntaxKeywordNS: NSColor = dynamicColor(name: "markdown.syntax.keyword", light: 0x7E3AA0, dark: 0xC892E8)
    public static let syntaxStringNS: NSColor = dynamicColor(name: "markdown.syntax.string", light: 0x16804A, dark: 0x52C994)
    public static let syntaxNumberNS: NSColor = dynamicColor(name: "markdown.syntax.number", light: 0xB8640B, dark: 0xEBB354)
    public static let syntaxTypeNS: NSColor = dynamicColor(name: "markdown.syntax.type", light: 0x355378, dark: 0x95B4D8)
    public static let syntaxAttributeNS: NSColor = dynamicColor(name: "markdown.syntax.attribute", light: 0x525257, dark: 0xAEAEB2)
    public static let syntaxMetaNS: NSColor = dynamicColor(name: "markdown.syntax.meta", light: 0x8A6D1B, dark: 0xD4B55D)
    public static let syntaxVariableNS: NSColor = dynamicColor(name: "markdown.syntax.variable", light: 0xA84448, dark: 0xE08C8F)

    // MARK: - Theme Factory

    public static let `default`: MarkdownTheme = makeTheme()

    public static func makeTheme(bodyTextColor: NSColor = bodyTextNS) -> MarkdownTheme {
        var theme = MarkdownTheme()

        let bodyFont = NSFont.systemFont(ofSize: 13.5, weight: .regular)
        let boldFont = NSFont.systemFont(ofSize: 13.5, weight: .semibold)
        let italicFont = makeItalicFont(from: bodyFont)
        let monoFont = NSFont.monospacedSystemFont(ofSize: 12.5, weight: .regular)

        theme.fonts.body = bodyFont
        theme.fonts.bold = boldFont
        theme.fonts.italic = italicFont
        theme.fonts.title = NSFont.systemFont(ofSize: 16, weight: .semibold)
        theme.fonts.largeTitle = NSFont.systemFont(ofSize: 18, weight: .semibold)
        theme.fonts.codeInline = monoFont
        theme.fonts.code = monoFont
        theme.fonts.footnote = NSFont.systemFont(ofSize: 11.5, weight: .regular)

        theme.spacings.final = 0
        theme.spacings.paragraph = 10
        theme.spacings.headingBefore = 12
        theme.spacings.general = 8
        theme.spacings.list = 6
        theme.spacings.cell = 24
        theme.sizes.bullet = 4

        theme.colors.body = bodyTextColor
        theme.colors.highlight = linkHighlightTextNS
        theme.colors.emphasis = emphasisUnderlineNS
        theme.colors.code = codeTextNS
        theme.colors.codeBackground = inlineCodeBackgroundNS
        theme.colors.codeBlockBackground = codeBlockBackgroundNS
        theme.colors.codeBlockBarBackground = codeBlockBarBackgroundNS
        theme.colors.selectionBackground = selectionBackgroundNS

        theme.table.cornerRadius = 12
        theme.table.borderWidth = FairyTheme.hairlineWidth
        theme.table.borderColor = tableBorderNS
        theme.table.headerBackgroundColor = tableHeaderBackgroundNS
        theme.table.cellBackgroundColor = tableCellBackgroundNS
        theme.table.stripeCellBackgroundColor = tableStripeCellBackgroundNS

        theme.syntax.comment = syntaxCommentNS
        theme.syntax.keyword = syntaxKeywordNS
        theme.syntax.string = syntaxStringNS
        theme.syntax.number = syntaxNumberNS
        theme.syntax.type = syntaxTypeNS
        theme.syntax.attribute = syntaxAttributeNS
        theme.syntax.meta = syntaxMetaNS
        theme.syntax.variable = syntaxVariableNS

        return theme
    }

    // MARK: - Private Helpers

    private static func makeItalicFont(from base: NSFont) -> NSFont {
        let converted = NSFontManager.shared.convert(base, toHaveTrait: .italicFontMask)
        if converted.fontDescriptor.symbolicTraits.contains(.italic) {
            return converted
        }
        var skew = CGAffineTransform(a: 1, b: 0, c: 0.2, d: 1, tx: 0, ty: 0)
        return CTFontCreateWithFontDescriptor(base.fontDescriptor as CTFontDescriptor, base.pointSize, &skew) as NSFont
    }

    private static func dynamicColor(name: String, light: UInt32, dark: UInt32) -> NSColor {
        NSColor(name: NSColor.Name("fairy.\(name)")) { appearance in
            let hex = FairyTheme.isDarkAppearance(appearance) ? dark : light
            return NSColor(
                srgbRed: CGFloat((hex >> 16) & 0xFF) / 255.0,
                green: CGFloat((hex >> 8) & 0xFF) / 255.0,
                blue: CGFloat(hex & 0xFF) / 255.0,
                alpha: 1.0
            )
        }
    }

    private static func dynamicRGBA(
        name: String,
        light: (CGFloat, CGFloat, CGFloat, CGFloat),
        dark: (CGFloat, CGFloat, CGFloat, CGFloat)
    ) -> NSColor {
        NSColor(name: NSColor.Name("fairy.\(name)")) { appearance in
            let c = FairyTheme.isDarkAppearance(appearance) ? dark : light
            return NSColor(srgbRed: c.0, green: c.1, blue: c.2, alpha: c.3)
        }
    }
}
