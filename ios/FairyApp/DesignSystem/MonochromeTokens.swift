import FairyCore
import SwiftUI
import UIKit

/// Fairy iOS V1.0 Apple-calibrated monochrome design token system.
/// 1:1 aligned with `fairy-ios-ui-spec-v1-0.md` §一.2 and `v3-0-arch-design.md` §7.
/// Strictly zero non-semantic cobalt blue; user bubbles use the isolated `UserBubblePaletteV55` channel.
public enum MonochromeTokens {
    // MARK: - Dynamic UIColor Tokens

    public static let surfaceGroupedUI = dynamicColor(light: 0xF5F5F7, dark: 0x000000)
    public static let surfaceCanvasUI = dynamicColor(light: 0xFFFFFF, dark: 0x141414)
    public static let surfaceElevatedUI = dynamicColor(light: 0xFFFFFF, dark: 0x1C1C1E)
    public static let surfaceSecondaryUI = dynamicColor(light: 0xEFEFF2, dark: 0x2C2C2E)

    public static let inkPrimaryUI = dynamicColor(light: 0x171717, dark: 0xF2F2F2)
    public static let inkSecondaryUI = dynamicColor(light: 0x525257, dark: 0xAEAEB2)
    public static let inkMutedUI = dynamicColor(light: 0x86868B, dark: 0x7A7A80)

    public static let hairlineSubtleUI = dynamicRGBA(
        light: (0, 0, 0, 0.07),
        dark: (1, 1, 1, 0.08)
    )
    public static let hairlineDefaultUI = dynamicRGBA(
        light: (0, 0, 0, 0.11),
        dark: (1, 1, 1, 0.12)
    )

    public static let accentPrimaryUI = dynamicColor(light: 0x171717, dark: 0xF2F2F2)
    /// Inverted foreground on `accentPrimary`: Light `#FFFFFF`, Dark `#141414` (never hardcoded white in Dark).
    public static let accentTextUI = dynamicColor(light: 0xFFFFFF, dark: 0x141414)

    public static let assistantBubbleUI = dynamicColor(light: 0xF3F3F5, dark: 0x202023)
    public static let codeBlockBgUI = dynamicColor(light: 0xFAFAFC, dark: 0x1B1B1E)
    public static let inlineCodeUI = dynamicRGBA(
        light: (0, 0, 0, 0.06),
        dark: (1, 1, 1, 0.10)
    )

    public static let semanticDangerUI = dynamicColor(light: 0xDC2626, dark: 0xFF6961)
    public static let semanticDangerSoftUI = dynamicRGBA(
        light: (0xDC / 255.0, 0x26 / 255.0, 0x26 / 255.0, 0.09),
        dark: (0xFF / 255.0, 0x69 / 255.0, 0x61 / 255.0, 0.15)
    )

    public static let semanticWarningUI = dynamicColor(light: 0xD97706, dark: 0xFBBF24)
    public static let semanticWarningSoftUI = dynamicRGBA(
        light: (0xD9 / 255.0, 0x77 / 255.0, 0x06 / 255.0, 0.12),
        dark: (0xFB / 255.0, 0xBF / 255.0, 0x24 / 255.0, 0.16)
    )

    public static let semanticSuccessUI = dynamicColor(light: 0x169A56, dark: 0x34D399)
    public static let semanticSuccessSoftUI = dynamicRGBA(
        light: (0x16 / 255.0, 0x9A / 255.0, 0x56 / 255.0, 0.10),
        dark: (0x34 / 255.0, 0xD3 / 255.0, 0x99 / 255.0, 0.14)
    )

    // MARK: - SwiftUI Color Tokens

    public static var surfaceGrouped: Color { Color(uiColor: surfaceGroupedUI) }
    public static var surfaceCanvas: Color { Color(uiColor: surfaceCanvasUI) }
    public static var surfaceElevated: Color { Color(uiColor: surfaceElevatedUI) }
    public static var surfaceSecondary: Color { Color(uiColor: surfaceSecondaryUI) }

    public static var inkPrimary: Color { Color(uiColor: inkPrimaryUI) }
    public static var inkSecondary: Color { Color(uiColor: inkSecondaryUI) }
    public static var inkMuted: Color { Color(uiColor: inkMutedUI) }

    public static var hairlineSubtle: Color { Color(uiColor: hairlineSubtleUI) }
    public static var hairlineDefault: Color { Color(uiColor: hairlineDefaultUI) }

    public static var accentPrimary: Color { Color(uiColor: accentPrimaryUI) }
    public static var accentText: Color { Color(uiColor: accentTextUI) }

    public static var assistantBubble: Color { Color(uiColor: assistantBubbleUI) }
    public static var codeBlockBg: Color { Color(uiColor: codeBlockBgUI) }
    public static var inlineCode: Color { Color(uiColor: inlineCodeUI) }

    public static var semanticDanger: Color { Color(uiColor: semanticDangerUI) }
    public static var semanticDangerSoft: Color { Color(uiColor: semanticDangerSoftUI) }
    public static var semanticWarning: Color { Color(uiColor: semanticWarningUI) }
    public static var semanticWarningSoft: Color { Color(uiColor: semanticWarningSoftUI) }
    public static var semanticSuccess: Color { Color(uiColor: semanticSuccessUI) }
    public static var semanticSuccessSoft: Color { Color(uiColor: semanticSuccessSoftUI) }

    public static let hairlineWidth: CGFloat = 0.5

    // MARK: - Isolated User Bubble V5.5 WCAG AA Channel

    public static func userBubbleBackgroundUI(for colorID: BotAvatarColorID) -> UIColor {
        let light = UserBubblePaletteV55.token(for: colorID, mode: .light).backgroundRGB
        let dark = UserBubblePaletteV55.token(for: colorID, mode: .dark).backgroundRGB
        return UIColor { traits in
            let rgb = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(red: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1.0)
        }
    }

    public static func userBubbleForegroundUI(for colorID: BotAvatarColorID) -> UIColor {
        let light = UserBubblePaletteV55.token(for: colorID, mode: .light).foregroundRGB
        let dark = UserBubblePaletteV55.token(for: colorID, mode: .dark).foregroundRGB
        return UIColor { traits in
            let rgb = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(red: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1.0)
        }
    }

    public static func userBubbleBackground(for colorID: BotAvatarColorID) -> Color {
        Color(uiColor: userBubbleBackgroundUI(for: colorID))
    }

    public static func userBubbleForeground(for colorID: BotAvatarColorID) -> Color {
        Color(uiColor: userBubbleForegroundUI(for: colorID))
    }

    /// 3D avatar swatch dot color sourced directly from `Bot3DPalette` (1:1 parity with Metal shader).
    public static func bot3DSwatchColor(for colorID: BotAvatarColorID) -> Color {
        let light = Bot3DPalette.token(for: colorID, mode: .light).frontRGB
        let dark = Bot3DPalette.token(for: colorID, mode: .dark).frontRGB
        return Color(uiColor: UIColor { traits in
            let rgb = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(red: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1.0)
        })
    }

    /// Semantic chart palette aligned with `FairyCore.ChartSemanticTone`.
    public static func chartToneColor(_ tone: ChartSemanticTone?, index: Int) -> Color {
        let resolved: ChartSemanticTone
        if let tone {
            resolved = tone
        } else {
            let order: [ChartSemanticTone] = [.emerald, .violet, .amber, .rose, .cyan, .cobalt]
            resolved = order[abs(index) % order.count]
        }
        switch resolved {
        case .emerald: return Color(uiColor: dynamicColor(light: 0x169A56, dark: 0x34D399))
        case .cobalt: return Color(uiColor: dynamicColor(light: 0x1472E6, dark: 0x60A5FA))
        case .amber: return Color(uiColor: dynamicColor(light: 0xD97706, dark: 0xFBBF24))
        case .violet: return Color(uiColor: dynamicColor(light: 0x7B5CE8, dark: 0xA78BFA))
        case .cyan: return Color(uiColor: dynamicColor(light: 0x0B8277, dark: 0x2DD4BF))
        case .rose: return Color(uiColor: dynamicColor(light: 0xD4267E, dark: 0xF472B6))
        }
    }

    // MARK: - Motion Springs (UI&UX V1.0 §一.3)

    public static let pressSpring = Animation.spring(response: 0.18, dampingFraction: 0.92)
    public static let interactiveSpring = Animation.spring(response: 0.24, dampingFraction: 0.86, blendDuration: 0.08)
    public static let dismissSpring = Animation.spring(response: 0.30, dampingFraction: 0.92)

    // MARK: - Helpers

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

    public static func hexString(of color: UIColor, style: UIUserInterfaceStyle) -> String {
        let resolved = color.resolvedColor(with: UITraitCollection(userInterfaceStyle: style))
        var r: CGFloat = 0
        var g: CGFloat = 0
        var b: CGFloat = 0
        var a: CGFloat = 0
        resolved.getRed(&r, green: &g, blue: &b, alpha: &a)
        return String(
            format: "#%02X%02X%02X",
            Int((r * 255.0).rounded()),
            Int((g * 255.0).rounded()),
            Int((b * 255.0).rounded())
        )
    }
}

/// Deterministic top navigation bar width budget for narrow (375–402pt) and wide (>402pt) screens.
/// Aligns with `fairy-ios-ui-spec-v1-0.md` §三.2 (`min(184, paneWidth - 2*max(leftW, rightW) - 16)` with 116pt floor).
public enum ChatTopBarLayoutBudget {
    public static let narrowWidthThreshold: CGFloat = 402
    public static let maxCenterCapsuleWidth: CGFloat = 184
    public static let minCenterCapsuleWidth: CGFloat = 116
    public static let horizontalGap: CGFloat = 16
    public static let compactDesktopCapsuleWidth: CGFloat = 44
    public static let expandedDesktopDeviceMaxWidth: CGFloat = 96
    public static let expandedDesktopSelectMaxWidth: CGFloat = 92

    public static func isCompactWidth(_ paneWidth: CGFloat) -> Bool {
        paneWidth <= narrowWidthThreshold
    }

    public static func centerBotCapsuleMaxWidth(
        paneWidth: CGFloat,
        leftSlotWidth: CGFloat,
        rightSlotWidth: CGFloat
    ) -> CGFloat {
        let sideMax = max(leftSlotWidth, rightSlotWidth)
        let available = paneWidth - 2.0 * sideMax - horizontalGap
        return max(minCenterCapsuleWidth, min(maxCenterCapsuleWidth, available))
    }
}

public extension BotAvatarColorID {
    var displayName: String {
        switch self {
        case .graphite: return "石墨黑"
        case .caramel: return "焦糖棕"
        case .coral: return "珊瑚红"
        case .orange: return "活力橙"
        case .amber: return "琥珀黄"
        case .emerald: return "翠绿"
        case .teal: return "青碧"
        case .sky: return "晴空蓝"
        case .violet: return "紫罗兰"
        case .rose: return "玫红"
        case .slate: return "岩灰"
        }
    }
}
