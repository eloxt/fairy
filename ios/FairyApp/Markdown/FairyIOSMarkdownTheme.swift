import MarkdownView
import UIKit

/// Fairy iOS monochrome dynamic `MarkdownTheme` factory calibrated 1:1 with
/// `fairy-ios-ui-spec-v2-0.md` Section 5.
/// Uses explicit dynamic `UIColor` providers across all surfaces, prose, selection, link highlight,
/// table, and syntax tokens so live Light/Dark switches never leak system blue or stale colors.
public enum FairyIOSMarkdownTheme {
    // MARK: - Dynamic Palette Tokens

    public static let bodyTextUI: UIColor = MonochromeTokens.inkPrimaryUI
    public static let linkHighlightUI: UIColor = MonochromeTokens.inkPrimaryUI
    public static let linkUnderlineUI: UIColor = MonochromeTokens.inkMutedUI
    public static let linkHighlightBackgroundUI: UIColor = dynamicRGBA(
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.10),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.14)
    )
    public static let emphasisUnderlineUI: UIColor = dynamicRGBA(
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.32),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.36)
    )
    public static let inlineCodeTextUI: UIColor = MonochromeTokens.inkPrimaryUI
    public static let inlineCodeBackgroundUI: UIColor = MonochromeTokens.inlineCodeUI
    public static let codeBlockBackgroundUI: UIColor = MonochromeTokens.codeBlockBgUI
    public static let codeBlockBarBackgroundUI: UIColor = dynamicColor(light: 0xF0F0F3, dark: 0x252529)
    public static let selectionBackgroundUI: UIColor = dynamicRGBA(
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.15),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.20)
    )

    public static let tableBorderUI: UIColor = MonochromeTokens.hairlineDefaultUI
    public static let tableHeaderBackgroundUI: UIColor = dynamicColor(light: 0xF0F0F3, dark: 0x27272B)
    public static let tableCellBackgroundUI: UIColor = dynamicColor(light: 0xFFFFFF, dark: 0x1B1B1E)
    public static let tableStripeBackgroundUI: UIColor = dynamicRGBA(
        light: (0, 0, 0, 0.025),
        dark: (1, 1, 1, 0.03)
    )

    // Unified 8-token low-saturation syntax palette shared across macOS and iOS.
    public static let syntaxCommentUI: UIColor = dynamicColor(light: 0x86868B, dark: 0x7A7A80)
    public static let syntaxKeywordUI: UIColor = dynamicColor(light: 0x7E3AA0, dark: 0xC892E8)
    public static let syntaxStringUI: UIColor = dynamicColor(light: 0x16804A, dark: 0x52C994)
    public static let syntaxNumberUI: UIColor = dynamicColor(light: 0xB8640B, dark: 0xEBB354)
    public static let syntaxTypeUI: UIColor = dynamicColor(light: 0x355378, dark: 0x95B4D8)
    public static let syntaxAttributeUI: UIColor = dynamicColor(light: 0x525257, dark: 0xAEAEB2)
    public static let syntaxMetaUI: UIColor = dynamicColor(light: 0x8A6D1B, dark: 0xD4B55D)
    public static let syntaxVariableUI: UIColor = dynamicColor(light: 0xA84448, dark: 0xE08C8F)

    /// Default Fairy iOS Markdown theme matching assistant bubbles and monochrome design tokens.
    public static let `default`: MarkdownTheme = makeTheme()

    /// Builds a `MarkdownTheme` calibrated for Fairy iOS with optional custom body ink color.
    public static func makeTheme(bodyTextColor: UIColor = bodyTextUI) -> MarkdownTheme {
        var theme = MarkdownTheme()

        theme.fonts.body = UIFont.systemFont(ofSize: 15.5, weight: .regular)
        theme.fonts.bold = UIFont.systemFont(ofSize: 15.5, weight: .semibold)
        theme.fonts.italic = UIFont.italicSystemFont(ofSize: 15.5)
        theme.fonts.title = UIFont.systemFont(ofSize: 17.5, weight: .semibold)
        theme.fonts.largeTitle = UIFont.systemFont(ofSize: 19.5, weight: .semibold)
        theme.fonts.codeInline = UIFont.monospacedSystemFont(ofSize: 14.0, weight: .regular)
        theme.fonts.code = UIFont.monospacedSystemFont(ofSize: 13.0, weight: .regular)
        theme.fonts.footnote = UIFont.systemFont(ofSize: 12.5, weight: .regular)

        theme.colors.body = bodyTextColor
        theme.colors.highlight = linkHighlightUI
        theme.colors.emphasis = emphasisUnderlineUI
        theme.colors.code = inlineCodeTextUI
        theme.colors.codeBackground = inlineCodeBackgroundUI
        theme.colors.codeBlockBackground = codeBlockBackgroundUI
        theme.colors.codeBlockBarBackground = codeBlockBarBackgroundUI
        theme.colors.selectionBackground = selectionBackgroundUI

        theme.spacings.final = 0
        theme.spacings.paragraph = 10
        theme.spacings.headingBefore = 14
        theme.spacings.general = 8
        theme.spacings.list = 5
        theme.spacings.cell = 24

        theme.sizes.bullet = 4

        theme.table.cornerRadius = 12
        theme.table.borderWidth = 0.5
        theme.table.borderColor = tableBorderUI
        theme.table.headerBackgroundColor = tableHeaderBackgroundUI
        theme.table.cellBackgroundColor = tableCellBackgroundUI
        theme.table.stripeCellBackgroundColor = tableStripeBackgroundUI

        theme.syntax.comment = syntaxCommentUI
        theme.syntax.keyword = syntaxKeywordUI
        theme.syntax.string = syntaxStringUI
        theme.syntax.number = syntaxNumberUI
        theme.syntax.type = syntaxTypeUI
        theme.syntax.attribute = syntaxAttributeUI
        theme.syntax.meta = syntaxMetaUI
        theme.syntax.variable = syntaxVariableUI

        return theme
    }

    /// Computes WCAG 2.1 contrast ratio between foreground and background colors for a given trait collection.
    public static func contrastRatio(
        between foreground: UIColor,
        and background: UIColor,
        traits: UITraitCollection
    ) -> CGFloat {
        let fgLum = relativeLuminance(of: foreground.resolvedColor(with: traits))
        let bgLum = relativeLuminance(of: background.resolvedColor(with: traits))
        let lighter = max(fgLum, bgLum)
        let darker = min(fgLum, bgLum)
        return (lighter + 0.05) / (darker + 0.05)
    }

    private static func relativeLuminance(of color: UIColor) -> CGFloat {
        var r: CGFloat = 0
        var g: CGFloat = 0
        var b: CGFloat = 0
        var a: CGFloat = 0
        color.getRed(&r, green: &g, blue: &b, alpha: &a)

        func linearize(_ c: CGFloat) -> CGFloat {
            c <= 0.03928 ? (c / 12.92) : pow((c + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * linearize(r) + 0.7152 * linearize(g) + 0.0722 * linearize(b)
    }

    private static func dynamicColor(light: UInt32, dark: UInt32) -> UIColor {
        UIColor { traits in
            let hex = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(
                red: CGFloat((hex >> 16) & 0xFF) / 255.0,
                green: CGFloat((hex >> 8) & 0xFF) / 255.0,
                blue: CGFloat(hex & 0xFF) / 255.0,
                alpha: 1.0
            )
        }
    }

    private static func dynamicRGBA(
        light: (CGFloat, CGFloat, CGFloat, CGFloat),
        dark: (CGFloat, CGFloat, CGFloat, CGFloat)
    ) -> UIColor {
        UIColor { traits in
            let c = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(red: c.0, green: c.1, blue: c.2, alpha: c.3)
        }
    }
}
