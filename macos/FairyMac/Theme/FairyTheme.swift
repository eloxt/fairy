import AppKit
import FairyCore
import SwiftUI

/// User-selectable color appearance preference (`system` / `light` / `dark`).
/// Applied natively via `NSApplication.shared.appearance`.
public enum FairyAppearancePreference: String, CaseIterable, Sendable, Codable, Equatable, Hashable, Identifiable {
    case system = "system"
    case light = "light"
    case dark = "dark"

    public var id: String { rawValue }

    public var nsAppearance: NSAppearance? {
        switch self {
        case .system: return nil
        case .light: return NSAppearance(named: .aqua)
        case .dark: return NSAppearance(named: .darkAqua)
        }
    }

    public var localizationKey: String {
        switch self {
        case .system: return "appearance.option.system"
        case .light: return "appearance.option.light"
        case .dark: return "appearance.option.dark"
        }
    }
}

/// Applies `FairyAppearancePreference` natively to `NSApplication.shared.appearance`.
@MainActor
public enum AppAppearanceController {
    private static let defaultsKey = "com.eloxt.fairy.appearance"

    public static func loadSaved(defaults: UserDefaults = .standard) -> FairyAppearancePreference {
        guard let raw = defaults.string(forKey: defaultsKey),
              let pref = FairyAppearancePreference(rawValue: raw) else {
            return .system
        }
        return pref
    }

    public static func apply(
        _ preference: FairyAppearancePreference,
        persist: Bool = true,
        defaults: UserDefaults = .standard
    ) {
        if persist {
            defaults.set(preference.rawValue, forKey: defaultsKey)
        }
        if let app = NSApp {
            app.appearance = preference.nsAppearance
        }
    }
}

/// Native macOS accessibility display preference queries.
@MainActor
public enum FairyAccessibility {
    public static var shouldReduceMotion: Bool {
        NSWorkspace.shared.accessibilityDisplayShouldReduceMotion
    }

    public static var shouldReduceTransparency: Bool {
        NSWorkspace.shared.accessibilityDisplayShouldReduceTransparency
    }
}

/// Fairy macOS V1.0 four-layer native depth & Apple-calibrated monochrome visual foundation.
/// Strictly zero non-semantic cobalt blue; user bubbles use the isolated `FairyCore.UserBubblePaletteV55` channel.
public enum FairyTheme {
    // MARK: - Four-Layer Native Depth Surfaces (100% Pure Neutral Gray, R = G = B)

    /// Layer 1 solid fallback when `NSWorkspace.shared.accessibilityDisplayShouldReduceTransparency` is enabled.
    public static let surfaceSidebarFallbackNS = dynamicColor(name: "surfaceSidebarFallback", light: 0xF2F2F2, dark: 0x161616)
    /// Layer 2 main chat canvas and authentication surface (`#FCFCFC` Light / `#141414` Dark).
    public static let surfaceCanvasNS = dynamicColor(name: "surfaceCanvas", light: 0xFCFCFC, dark: 0x141414)
    /// Layer 3 right inspector and modal scroll surface (`#F3F3F3` Light / `#1C1C1C` Dark).
    public static let surfaceInspectorNS = dynamicColor(name: "surfaceInspector", light: 0xF3F3F3, dark: 0x1C1C1C)
    /// Settings window backdrop (`#F3F3F3` Light / `#1A1A1A` Dark) preventing macOS 26/27 stark-white window washout.
    public static let surfaceSettingsNS = dynamicColor(name: "surfaceSettings", light: 0xF3F3F3, dark: 0x1A1A1A)
    /// Settings grouped section card surface (`#FFFFFF` Light / `#242424` Dark).
    public static let surfaceSettingsCardNS = dynamicColor(name: "surfaceSettingsCard", light: 0xFFFFFF, dark: 0x242424)
    /// Layer 4 elevated cards, controls, inputs, popovers, and ReduceTransparency floating fallbacks.
    public static let surfaceElevatedNS = dynamicColor(name: "surfaceElevated", light: 0xFFFFFF, dark: 0x1E1E1E)
    /// Recessed shallow well for sub-panels, shortcut keycaps, and gentle guidance strips.
    public static let modalWellNS = dynamicColor(name: "modalWell", light: 0xF3F3F3, dark: 0x181818)

    // MARK: - Hairline Borders (0.5pt = 1px @2x Retina)

    public static let hairlineWidth: CGFloat = 0.5

    public static let hairlineSubtleNS = dynamicRGBA(
        name: "hairlineSubtle",
        light: (0, 0, 0, 0.07),
        dark: (1, 1, 1, 0.07)
    )
    public static let hairlineDefaultNS = dynamicRGBA(
        name: "hairlineDefault",
        light: (0, 0, 0, 0.11),
        dark: (1, 1, 1, 0.11)
    )
    public static let hairlineStrongNS = dynamicRGBA(
        name: "hairlineStrong",
        light: (0, 0, 0, 0.24),
        dark: (1, 1, 1, 0.26)
    )

    // MARK: - Translucent Ink Fill Ladder

    public static let inkFillHoverNS = dynamicRGBA(
        name: "inkFillHover",
        light: (0, 0, 0, 0.055),
        dark: (1, 1, 1, 0.065)
    )
    public static let inkFillSelectedNS = dynamicRGBA(
        name: "inkFillSelected",
        light: (0, 0, 0, 0.075),
        dark: (1, 1, 1, 0.095)
    )
    public static let inkFillPressedNS = dynamicRGBA(
        name: "inkFillPressed",
        light: (0, 0, 0, 0.14),
        dark: (1, 1, 1, 0.16)
    )

    // MARK: - Segmented Control Surface Tokens (100% Pure Neutral Gray, R = G = B)

    public static let segmentedTrackNavigationFillNS = dynamicRGBA(
        name: "segmentedTrackNavigationFill",
        light: (0, 0, 0, 0.06),
        dark: (0, 0, 0, 0.28)
    )
    public static let segmentedTrackNavigationBorderNS = dynamicRGBA(
        name: "segmentedTrackNavigationBorder",
        light: (0, 0, 0, 0.08),
        dark: (1, 1, 1, 0.08)
    )
    public static let segmentedTrackCardFillNS = dynamicRGBA(
        name: "segmentedTrackCardFill",
        light: (0, 0, 0, 0.09),
        dark: (0, 0, 0, 0.32)
    )
    public static let segmentedTrackCardBorderNS = dynamicRGBA(
        name: "segmentedTrackCardBorder",
        light: (0, 0, 0, 0.11),
        dark: (1, 1, 1, 0.09)
    )
    public static let segmentedInactiveHoverNS = dynamicRGBA(
        name: "segmentedInactiveHover",
        light: (0, 0, 0, 0.05),
        dark: (1, 1, 1, 0.06)
    )
    /// Solid active capsule fill for macOS 14–15 / Reduce Transparency fallback:
    /// `#FFFFFF` in Light, `#363636` in Dark (aligned with Dark Liquid Glass elevation above `#242424` cards).
    public static let segmentedSolidActiveFillNS = dynamicColor(
        name: "segmentedSolidActiveFill",
        light: 0xFFFFFF,
        dark: 0x363636
    )

    // MARK: - Three-Tier Monochrome Text (100% Pure Neutral Gray, R = G = B)

    public static let inkPrimaryNS = dynamicColor(name: "inkPrimary", light: 0x171717, dark: 0xF2F2F2)
    public static let inkSecondaryNS = dynamicColor(name: "inkSecondary", light: 0x666666, dark: 0xA0A0A0)
    public static let inkMutedNS = dynamicColor(name: "inkMuted", light: 0x8E8E8E, dark: 0x707070)

    // MARK: - Primary Monochrome Accent & Inverted Text

    public static let accentPrimaryNS = dynamicColor(name: "accentPrimary", light: 0x171717, dark: 0xF2F2F2)
    public static let accentTextNS = dynamicColor(name: "accentText", light: 0xFFFFFF, dark: 0x141414)

    // MARK: - Chat Bubbles & Code Surfaces (100% Pure Neutral Gray, R = G = B)

    public static let assistantBubbleNS = dynamicColor(name: "assistantBubble", light: 0xF0F0F0, dark: 0x202020)
    public static let codeBlockBgNS = dynamicColor(name: "codeBlockBg", light: 0xF5F5F5, dark: 0x1B1B1B)
    public static let inlineCodeNS = dynamicRGBA(
        name: "inlineCode",
        light: (0, 0, 0, 0.06),
        dark: (1, 1, 1, 0.10)
    )

    // MARK: - Strict Semantic Whitelist (Danger / Warning / Success)

    public static let semanticDangerNS = dynamicColor(name: "semanticDanger", light: 0xDC2626, dark: 0xFF6961)
    /// High-contrast destructive `.borderedProminent` fill (`#C81E1E`, ~5.7:1 WCAG AA with `#FFFFFF` in both Light & Dark).
    public static let destructiveButtonFillNS = dynamicColor(name: "destructiveButtonFill", light: 0xC81E1E, dark: 0xC81E1E)
    public static let semanticDangerSoftNS = dynamicRGBA(
        name: "semanticDangerSoft",
        light: (0xDC / 255.0, 0x26 / 255.0, 0x26 / 255.0, 0.09),
        dark: (0xFF / 255.0, 0x69 / 255.0, 0x61 / 255.0, 0.15)
    )

    public static let semanticWarningNS = dynamicColor(name: "semanticWarning", light: 0xB45309, dark: 0xFBBF24)
    public static let semanticWarningSoftNS = dynamicRGBA(
        name: "semanticWarningSoft",
        light: (0xD9 / 255.0, 0x77 / 255.0, 0x06 / 255.0, 0.12),
        dark: (0xFB / 255.0, 0xBF / 255.0, 0x24 / 255.0, 0.16)
    )

    public static let semanticSuccessNS = dynamicColor(name: "semanticSuccess", light: 0x169A56, dark: 0x34D399)
    public static let semanticSuccessSoftNS = dynamicRGBA(
        name: "semanticSuccessSoft",
        light: (0x16 / 255.0, 0x9A / 255.0, 0x56 / 255.0, 0.10),
        dark: (0x34 / 255.0, 0xD3 / 255.0, 0x99 / 255.0, 0.14)
    )

    // MARK: - Subtle Neutral Composer Focus Contrast Line

    public static let composerFocusedBorderNS = dynamicRGBA(
        name: "composerFocusedBorder",
        light: (0, 0, 0, 0.22),
        dark: (1, 1, 1, 0.26)
    )

    // MARK: - SwiftUI Color Bridge

    public static var surfaceSidebarFallback: Color { Color(nsColor: surfaceSidebarFallbackNS) }
    public static var surfaceCanvas: Color { Color(nsColor: surfaceCanvasNS) }
    public static var surfaceInspector: Color { Color(nsColor: surfaceInspectorNS) }
    public static var surfaceSettings: Color { Color(nsColor: surfaceSettingsNS) }
    public static var surfaceSettingsCard: Color { Color(nsColor: surfaceSettingsCardNS) }
    public static var surfaceElevated: Color { Color(nsColor: surfaceElevatedNS) }
    public static var modalWell: Color { Color(nsColor: modalWellNS) }

    public static var hairlineSubtle: Color { Color(nsColor: hairlineSubtleNS) }
    public static var hairlineDefault: Color { Color(nsColor: hairlineDefaultNS) }
    public static var hairlineStrong: Color { Color(nsColor: hairlineStrongNS) }

    public static var inkFillHover: Color { Color(nsColor: inkFillHoverNS) }
    public static var inkFillSelected: Color { Color(nsColor: inkFillSelectedNS) }
    public static var inkFillPressed: Color { Color(nsColor: inkFillPressedNS) }

    public static var segmentedTrackNavigationFill: Color { Color(nsColor: segmentedTrackNavigationFillNS) }
    public static var segmentedTrackNavigationBorder: Color { Color(nsColor: segmentedTrackNavigationBorderNS) }
    public static var segmentedTrackCardFill: Color { Color(nsColor: segmentedTrackCardFillNS) }
    public static var segmentedTrackCardBorder: Color { Color(nsColor: segmentedTrackCardBorderNS) }
    public static var segmentedInactiveHover: Color { Color(nsColor: segmentedInactiveHoverNS) }
    public static var segmentedSolidActiveFill: Color { Color(nsColor: segmentedSolidActiveFillNS) }

    public static var inkPrimary: Color { Color(nsColor: inkPrimaryNS) }
    public static var inkSecondary: Color { Color(nsColor: inkSecondaryNS) }
    public static var inkMuted: Color { Color(nsColor: inkMutedNS) }

    public static var accentPrimary: Color { Color(nsColor: accentPrimaryNS) }
    public static var accentText: Color { Color(nsColor: accentTextNS) }

    public static var assistantBubble: Color { Color(nsColor: assistantBubbleNS) }
    public static var codeBlockBg: Color { Color(nsColor: codeBlockBgNS) }
    public static var inlineCode: Color { Color(nsColor: inlineCodeNS) }

    public static var semanticDanger: Color { Color(nsColor: semanticDangerNS) }
    public static var destructiveButtonFill: Color { Color(nsColor: destructiveButtonFillNS) }
    public static var semanticDangerSoft: Color { Color(nsColor: semanticDangerSoftNS) }
    public static var semanticWarning: Color { Color(nsColor: semanticWarningNS) }
    public static var semanticWarningSoft: Color { Color(nsColor: semanticWarningSoftNS) }
    public static var semanticSuccess: Color { Color(nsColor: semanticSuccessNS) }
    public static var semanticSuccessSoft: Color { Color(nsColor: semanticSuccessSoftNS) }

    // MARK: - Isolated 11-Color WCAG AA User Bubble Channel

    public static func userBubbleBackgroundNS(for colorID: BotAvatarColorID) -> NSColor {
        let light = UserBubblePaletteV55.token(for: colorID, mode: .light).backgroundRGB
        let dark = UserBubblePaletteV55.token(for: colorID, mode: .dark).backgroundRGB
        return NSColor(name: NSColor.Name("fairy.userBubble.bg.\(colorID.rawValue)")) { appearance in
            let rgb = isDarkAppearance(appearance) ? dark : light
            return NSColor(srgbRed: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1.0)
        }
    }

    public static func userBubbleForegroundNS(for colorID: BotAvatarColorID) -> NSColor {
        let light = UserBubblePaletteV55.token(for: colorID, mode: .light).foregroundRGB
        let dark = UserBubblePaletteV55.token(for: colorID, mode: .dark).foregroundRGB
        return NSColor(name: NSColor.Name("fairy.userBubble.fg.\(colorID.rawValue)")) { appearance in
            let rgb = isDarkAppearance(appearance) ? dark : light
            return NSColor(srgbRed: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1.0)
        }
    }

    public static func userBubbleBackground(for colorID: BotAvatarColorID) -> Color {
        Color(nsColor: userBubbleBackgroundNS(for: colorID))
    }

    public static func userBubbleForeground(for colorID: BotAvatarColorID) -> Color {
        Color(nsColor: userBubbleForegroundNS(for: colorID))
    }

    public static func bot3DSwatchColor(for colorID: BotAvatarColorID) -> Color {
        let light = Bot3DPalette.token(for: colorID, mode: .light).frontRGB
        let dark = Bot3DPalette.token(for: colorID, mode: .dark).frontRGB
        return Color(nsColor: NSColor(name: NSColor.Name("fairy.bot3D.swatch.\(colorID.rawValue)")) { appearance in
            let rgb = isDarkAppearance(appearance) ? dark : light
            return NSColor(srgbRed: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1.0)
        })
    }

    // MARK: - 7-Step SF Pro Optical Typography

    public enum Typography {
        public static let title22 = Font.system(size: 22, weight: .semibold)
        public static let heading17 = Font.system(size: 17, weight: .semibold)
        public static let subhead15 = Font.system(size: 15, weight: .semibold)
        public static let body14 = Font.system(size: 14, weight: .medium)
        public static let body13 = Font.system(size: 13, weight: .regular)
        public static let body13Medium = Font.system(size: 13, weight: .medium)
        public static let caption12 = Font.system(size: 12, weight: .regular)
        public static let caption12Medium = Font.system(size: 12, weight: .medium)
        public static let micro11 = Font.system(size: 11, weight: .medium)
        public static let codeMono = Font.system(size: 12.5, weight: .regular, design: .monospaced)

        public static let trackingTitle22: CGFloat = -0.35
        public static let trackingHeading17: CGFloat = -0.22
        public static let trackingSubhead15: CGFloat = -0.12
        public static let trackingBody14: CGFloat = -0.05
        public static let trackingBody13: CGFloat = 0.0
        public static let trackingCaption12: CGFloat = 0.04
        public static let trackingMicro11: CGFloat = 0.12
    }

    // MARK: - Control Geometry Constants

    public enum Metrics {
        public static let standardButtonHeight: CGFloat = 30
        public static let standardButtonRadius: CGFloat = 7
        public static let authInputHeight: CGFloat = 36
        public static let authInputRadius: CGFloat = 8
        public static let subtleTransitionDuration: Double = 0.14
    }

    // MARK: - Color Resolution & Inspection Utilities

    public static func isDarkAppearance(_ appearance: NSAppearance) -> Bool {
        appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
    }

    public static func hexString(of color: NSColor, dark: Bool) -> String {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        var hex = "#000000"
        appearance.performAsCurrentDrawingAppearance {
            if let srgb = color.usingColorSpace(.sRGB) {
                let r = Int((srgb.redComponent * 255.0).rounded())
                let g = Int((srgb.greenComponent * 255.0).rounded())
                let b = Int((srgb.blueComponent * 255.0).rounded())
                hex = String(format: "#%02X%02X%02X", r, g, b)
            }
        }
        return hex
    }

    private static func dynamicColor(name: String, light: UInt32, dark: UInt32) -> NSColor {
        NSColor(name: NSColor.Name("fairy.\(name)")) { appearance in
            let hex = isDarkAppearance(appearance) ? dark : light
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
            let c = isDarkAppearance(appearance) ? dark : light
            return NSColor(srgbRed: c.0, green: c.1, blue: c.2, alpha: c.3)
        }
    }
}

// MARK: - Global Monochrome Accent Guardrail & Typography Helpers

public extension View {
    /// Enforces Fairy's monochrome accent (`#171717` Light / `#F2F2F2` Dark) across all native
    /// SwiftUI controls (`Toggle(.switch)`, `Picker(.segmented)`, `.borderedProminent`, links,
    /// selection highlights) so macOS system blue never leaks regardless of user System Settings.
    func fairyNativeAccentGuard() -> some View {
        self
            .tint(FairyTheme.accentPrimary)
            .accentColor(FairyTheme.accentPrimary)
    }

    /// Adaptive foreground color for native `.borderedProminent` button labels:
    /// - Active window + enabled: `accentText` (`#FFFFFF` Light on `#171717`, `#141414` Dark on `#F2F2F2`)
    ///   or `#FFFFFF` for destructive red prominent buttons.
    /// - Inactive window (`controlActiveState == .inactive`): `inkPrimary` so labels remain
    ///   crisp and readable on macOS's neutral inactive button bezel in both Light and Dark modes.
    /// - Disabled: `disabledButtonForeground` (WCAG AA >= 4.5:1).
    func fairyProminentButtonLabel(isDestructive: Bool = false) -> some View {
        modifier(FairyProminentButtonLabelModifier(isDestructive: isDestructive))
    }

    /// Enforces tabular monospaced digits across all numeric readouts.
    func fairyMonospacedDigits() -> some View {
        self.monospacedDigit()
    }
}

private enum FairyProminentForegroundResolver {
    static func color(
        isEnabled: Bool,
        controlActiveState: ControlActiveState,
        isDestructive: Bool
    ) -> Color {
        if !isEnabled {
            return FairyTheme.disabledButtonForeground
        }
        if controlActiveState == .inactive {
            return FairyTheme.inkPrimary
        }
        return isDestructive ? Color.white : FairyTheme.accentText
    }
}

private struct FairyProminentButtonLabelModifier: ViewModifier {
    let isDestructive: Bool
    @Environment(\.controlActiveState) private var controlActiveState
    @Environment(\.isEnabled) private var isEnabled

    func body(content: Content) -> some View {
        content.foregroundStyle(
            FairyProminentForegroundResolver.color(
                isEnabled: isEnabled,
                controlActiveState: controlActiveState,
                isDestructive: isDestructive
            )
        )
    }
}

/// High-contrast `ProgressView` spinner sized and tinted for native `.borderedProminent` buttons
/// so spinner spokes remain clearly visible on inverted monochrome and destructive fills.
public struct FairyProminentProgressView: View {
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.controlActiveState) private var controlActiveState
    @Environment(\.isEnabled) private var isEnabled
    public let isDestructive: Bool

    public init(isDestructive: Bool = false) {
        self.isDestructive = isDestructive
    }

    private var effectiveColorScheme: ColorScheme {
        if !isEnabled || controlActiveState == .inactive {
            return colorScheme
        }
        if isDestructive {
            return .dark
        }
        return colorScheme == .dark ? .light : .dark
    }

    private var resolvedTint: Color {
        FairyProminentForegroundResolver.color(
            isEnabled: isEnabled,
            controlActiveState: controlActiveState,
            isDestructive: isDestructive
        )
    }

    public var body: some View {
        ProgressView()
            .controlSize(.small)
            .tint(resolvedTint)
            .environment(\.colorScheme, effectiveColorScheme)
    }
}

// MARK: - Layer 1 Native Sidebar Material with Reduce Transparency Fallback

/// Native AppKit sidebar surface:
/// - macOS 26+ (non-ReduceTransparency): transparent so `NSSplitViewItem(sidebarWithViewController:)`
///   renders its native floating Liquid Glass sidebar chrome cleanly without double-blurring.
/// - macOS 14/15: `NSVisualEffectView(.sidebar, .behindWindow)`.
/// - Reduce Transparency (all macOS versions): pure-neutral `surfaceSidebarFallback` (`#F2F2F2 / #161616`).
public struct FairySidebarVisualEffectBackground: View {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    public init() {}

    public var body: some View {
        if reduceTransparency || FairyAccessibility.shouldReduceTransparency {
            FairyTheme.surfaceSidebarFallback
        } else if #available(macOS 26.0, *) {
            Color.clear
        } else {
            SidebarVisualEffectRepresentable()
        }
    }
}

private struct SidebarVisualEffectRepresentable: NSViewRepresentable {
    func makeNSView(context: Context) -> NSVisualEffectView {
        let view = NSVisualEffectView()
        view.material = .sidebar
        view.blendingMode = .behindWindow
        view.state = .followsWindowActiveState
        return view
    }

    func updateNSView(_ nsView: NSVisualEffectView, context: Context) {
        nsView.material = .sidebar
        nsView.blendingMode = .behindWindow
        nsView.state = .followsWindowActiveState
    }
}

// MARK: - Flipped AppKit Container

/// Pure AppKit top-down (`isFlipped == true`) container view so subviews positioned
/// with `cursorY` from `0` downward align identically with their parent's coordinate system.
@MainActor
public final class FlippedNSView: NSView {
    public override var isFlipped: Bool { true }
}

public extension FairyTheme {
    /// High-contrast disabled primary button surface (`>= 4.5:1` with `disabledButtonForegroundNS` in Light & Dark).
    static let disabledButtonBackgroundNS: NSColor = dynamicColor(
        name: "disabledButtonBackground",
        light: 0xECECEC,
        dark: 0x2C2C2C
    )
    static var disabledButtonBackground: Color { Color(nsColor: disabledButtonBackgroundNS) }

    /// High-contrast disabled primary button foreground (never double-dimmed by SwiftUI `.disabled`).
    static let disabledButtonForegroundNS: NSColor = dynamicColor(
        name: "disabledButtonForeground",
        light: 0x636363,
        dark: 0x9A9A9A
    )
    static var disabledButtonForeground: Color { Color(nsColor: disabledButtonForegroundNS) }

    /// All non-semantic UI gray tokens that must strictly satisfy `R == G == B` in both Light and Dark modes.
    static var allPureNeutralGrayTokensForTesting: [(name: String, color: NSColor)] {
        [
            ("surfaceSidebarFallback", surfaceSidebarFallbackNS),
            ("surfaceCanvas", surfaceCanvasNS),
            ("surfaceInspector", surfaceInspectorNS),
            ("surfaceSettings", surfaceSettingsNS),
            ("surfaceSettingsCard", surfaceSettingsCardNS),
            ("surfaceElevated", surfaceElevatedNS),
            ("modalWell", modalWellNS),
            ("inkPrimary", inkPrimaryNS),
            ("inkSecondary", inkSecondaryNS),
            ("inkMuted", inkMutedNS),
            ("accentPrimary", accentPrimaryNS),
            ("accentText", accentTextNS),
            ("assistantBubble", assistantBubbleNS),
            ("codeBlockBg", codeBlockBgNS),
            ("disabledButtonBackground", disabledButtonBackgroundNS),
            ("disabledButtonForeground", disabledButtonForegroundNS),
            ("segmentedTrackNavigationFill", segmentedTrackNavigationFillNS),
            ("segmentedTrackNavigationBorder", segmentedTrackNavigationBorderNS),
            ("segmentedTrackCardFill", segmentedTrackCardFillNS),
            ("segmentedTrackCardBorder", segmentedTrackCardBorderNS),
            ("segmentedInactiveHover", segmentedInactiveHoverNS),
            ("segmentedSolidActiveFill", segmentedSolidActiveFillNS),
        ]
    }
}

// MARK: - macOS 26+ Liquid Glass Dual-Track Helpers (macOS 14.0 Deployment Target)

public extension View {
    /// Applies native `.buttonStyle(.glass)` on macOS 26+ when Reduce Transparency is off,
    /// gracefully falling back to `.buttonStyle(.borderless)` on macOS 14/15 or Reduce Transparency.
    @ViewBuilder
    func fairyAdaptiveGlassChromeButtonStyle() -> some View {
        modifier(FairyAdaptiveGlassChromeButtonStyleModifier())
    }

    /// Applies native `.buttonStyle(.glass)` on macOS 26+ when Reduce Transparency is off for `Menu` chrome,
    /// explicitly falling back to `.menuStyle(.borderlessButton)` on macOS 14/15 or Reduce Transparency so
    /// top-bar menus never degrade into bordered gray system buttons.
    @ViewBuilder
    func fairyAdaptiveGlassChromeMenuStyle() -> some View {
        modifier(FairyAdaptiveGlassChromeMenuStyleModifier())
    }
}

private struct FairyAdaptiveGlassChromeButtonStyleModifier: ViewModifier {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    func body(content: Content) -> some View {
        if #available(macOS 26.0, *), !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            content.buttonStyle(.glass)
        } else {
            content.buttonStyle(.borderless)
        }
    }
}

private struct FairyAdaptiveGlassChromeMenuStyleModifier: ViewModifier {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    func body(content: Content) -> some View {
        if #available(macOS 26.0, *), !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            content
                .buttonStyle(.glass)
                .menuIndicator(.hidden)
        } else {
            content
                .menuStyle(.borderlessButton)
                .menuIndicator(.hidden)
        }
    }
}

/// Applies macOS 26+ Liquid Glass-harmonized styling to `Form(.grouped)` pages over a calibrated
/// neutral backdrop (`surfaceSettings` `#F3F3F3 / #1A1A1A` or `surfaceInspector` `#F3F3F3 / #1C1C1C`)
/// so every grouped form across Settings, Inspector, and Modals shares crisp `#FFFFFF / #242424`
/// grouped cards with `0.5pt` hairlineSubtle borders and zero stark-white washout.
public extension View {
    func fairyGroupedFormSurface(backdrop: Color = FairyTheme.surfaceSettings) -> some View {
        self
            .listRowBackground(FairyTheme.surfaceSettingsCard)
            .scrollContentBackground(.hidden)
            .background(backdrop)
            .overlay(
                FairySettingsCardSurfaceBridge()
                    .allowsHitTesting(false)
            )
    }

    func fairySettingsGroupedSurface() -> some View {
        fairyGroupedFormSurface(backdrop: FairyTheme.surfaceSettings)
    }

    func fairyInspectorGroupedSurface() -> some View {
        fairyGroupedFormSurface(backdrop: FairyTheme.surfaceInspector)
    }

    /// Punches a true transparent ring (`ringWidth`) around a circular badge dot (`dotSize`) on
    /// translucent vibrancy / non-glass surfaces using `.compositingGroup()` + `.destinationOut`.
    /// Returns `self` directly when `!isVisible` so zero offscreen compositing occurs when hidden.
    @ViewBuilder
    func fairyCutoutBadgeDot(
        isVisible: Bool,
        color: Color,
        dotSize: CGFloat = 6,
        ringWidth: CGFloat = 1.5,
        alignment: Alignment = .topTrailing,
        offset: CGSize = .zero
    ) -> some View {
        if isVisible {
            let cutoutDiameter = dotSize + ringWidth * 2
            let adjustX: CGFloat = {
                switch alignment.horizontal {
                case .leading: return -ringWidth
                case .center: return 0
                default: return ringWidth
                }
            }()
            let adjustY: CGFloat = {
                switch alignment.vertical {
                case .top: return -ringWidth
                case .center: return 0
                default: return ringWidth
                }
            }()

            ZStack(alignment: alignment) {
                self

                Circle()
                    .fill(Color.black)
                    .frame(width: cutoutDiameter, height: cutoutDiameter)
                    .blendMode(.destinationOut)
                    .offset(x: offset.width + adjustX, y: offset.height + adjustY)
                    .allowsHitTesting(false)

                Circle()
                    .fill(color)
                    .frame(width: dotSize, height: dotSize)
                    .offset(offset)
                    .allowsHitTesting(false)
            }
            .compositingGroup()
        } else {
            self
        }
    }

    /// Cuts a transparent ring around a circular badge dot using an `eoFill` inverted circular `.mask`
    /// (`CALayer.mask`) instead of `.compositingGroup()` + `.destinationOut`, keeping hosted AppKit
    /// `MTKView` Metal layers intact with zero offscreen rasterization flicker.
    @ViewBuilder
    func fairyMaskedCutoutBadgeDot(
        isVisible: Bool,
        color: Color,
        dotSize: CGFloat = 6,
        ringWidth: CGFloat = 1.5,
        alignment: Alignment = .topTrailing,
        offset: CGSize = .zero
    ) -> some View {
        if isVisible {
            ZStack(alignment: alignment) {
                self
                    .mask(
                        FairyInvertedCircleCutoutShape(
                            dotSize: dotSize,
                            ringWidth: ringWidth,
                            alignment: alignment,
                            offset: offset
                        )
                        .fill(style: FillStyle(eoFill: true))
                    )

                Circle()
                    .fill(color)
                    .frame(width: dotSize, height: dotSize)
                    .offset(offset)
                    .allowsHitTesting(false)
            }
        } else {
            self
        }
    }
}

private struct FairyInvertedCircleCutoutShape: Shape {
    let dotSize: CGFloat
    let ringWidth: CGFloat
    let alignment: Alignment
    let offset: CGSize

    func path(in rect: CGRect) -> Path {
        var path = Path()
        path.addRect(rect.insetBy(dx: -32, dy: -32))
        let dotOriginX: CGFloat
        switch alignment.horizontal {
        case .leading:
            dotOriginX = rect.minX
        case .center:
            dotOriginX = rect.midX - dotSize * 0.5
        default:
            dotOriginX = rect.maxX - dotSize
        }
        let dotOriginY: CGFloat
        switch alignment.vertical {
        case .top:
            dotOriginY = rect.minY
        case .center:
            dotOriginY = rect.midY - dotSize * 0.5
        default:
            dotOriginY = rect.maxY - dotSize
        }
        let cutoutDiameter = dotSize + ringWidth * 2
        let cutoutRect = CGRect(
            x: dotOriginX + offset.width - ringWidth,
            y: dotOriginY + offset.height - ringWidth,
            width: cutoutDiameter,
            height: cutoutDiameter
        )
        path.addEllipse(in: cutoutRect)
        return path
    }
}

// MARK: - Unified Interactive Button Styles (Activating `inkFillPressed` + ReduceMotion)

/// Standard borderless icon button style across Inspector, Sidebar, Settings, and Floating Chrome:
/// - Hover: `inkFillHover` (or `semanticDangerSoft` if destructive) + icon lifts to `inkPrimary`.
/// - Pressed: `inkFillPressed` + `0.95` subtle micro-scale (suppressed under Reduce Motion).
public struct FairyIconButtonStyle: ButtonStyle {
    public let size: CGFloat
    public let cornerRadius: CGFloat
    public let isCircular: Bool
    public let isDestructive: Bool
    public let normalForeground: Color
    public let hoverForeground: Color
    public let pressedScale: CGFloat

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var isEnabled

    public init(
        size: CGFloat = 26,
        cornerRadius: CGFloat = 7,
        isCircular: Bool = false,
        isDestructive: Bool = false,
        normalForeground: Color = FairyTheme.inkSecondary,
        hoverForeground: Color = FairyTheme.inkPrimary,
        pressedScale: CGFloat = 0.95
    ) {
        self.size = size
        self.cornerRadius = cornerRadius
        self.isCircular = isCircular
        self.isDestructive = isDestructive
        self.normalForeground = normalForeground
        self.hoverForeground = hoverForeground
        self.pressedScale = pressedScale
    }

    public func makeBody(configuration: Configuration) -> some View {
        let effectiveHovered = isHovered && isEnabled
        let isPressed = configuration.isPressed && isEnabled
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let fg: Color = {
            if !isEnabled {
                return FairyTheme.inkMuted.opacity(0.55)
            }
            if isDestructive {
                return (effectiveHovered || isPressed) ? FairyTheme.semanticDanger : normalForeground
            }
            return (effectiveHovered || isPressed) ? hoverForeground : normalForeground
        }()
        let bg: Color = {
            if !isEnabled {
                return .clear
            }
            if isPressed {
                return isDestructive ? FairyTheme.semanticDanger.opacity(0.22) : FairyTheme.inkFillPressed
            }
            if effectiveHovered {
                return isDestructive ? FairyTheme.semanticDangerSoft : FairyTheme.inkFillHover
            }
            return .clear
        }()

        return configuration.label
            .foregroundStyle(fg)
            .frame(width: size, height: size)
            .background {
                if isCircular {
                    Circle().fill(bg)
                } else {
                    RoundedRectangle(cornerRadius: cornerRadius, style: .continuous).fill(bg)
                }
            }
            .contentShape(
                isCircular
                    ? AnyShape(Circle())
                    : AnyShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            )
            .scaleEffect(isPressed && !shouldReduceMotion ? pressedScale : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.12), value: effectiveHovered)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.08), value: isPressed)
            .onHover { isHovered = $0 }
    }
}

/// Interactive row button style (e.g. expanded sidebar user profile row, clickable inspector rows,
/// borderless card destructive action rows):
/// - Hover: `inkFillHover` (or `semanticDangerSoft` if destructive).
/// - Pressed: `inkFillPressed` + `0.985` micro-scale (suppressed under Reduce Motion).
public struct FairyInteractiveRowButtonStyle: ButtonStyle {
    public let cornerRadius: CGFloat
    public let horizontalPadding: CGFloat
    public let verticalPadding: CGFloat
    public let pressedScale: CGFloat
    public let isDestructive: Bool

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var isEnabled

    public init(
        cornerRadius: CGFloat = 10,
        horizontalPadding: CGFloat = 8,
        verticalPadding: CGFloat = 5,
        pressedScale: CGFloat = 0.985,
        isDestructive: Bool = false
    ) {
        self.cornerRadius = cornerRadius
        self.horizontalPadding = horizontalPadding
        self.verticalPadding = verticalPadding
        self.pressedScale = pressedScale
        self.isDestructive = isDestructive
    }

    public func makeBody(configuration: Configuration) -> some View {
        let effectiveHovered = isHovered && isEnabled
        let isPressed = configuration.isPressed && isEnabled
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let bg: Color = {
            if !isEnabled { return .clear }
            if isPressed {
                return isDestructive ? FairyTheme.semanticDanger.opacity(0.18) : FairyTheme.inkFillPressed
            }
            if effectiveHovered {
                return isDestructive ? FairyTheme.semanticDangerSoft : FairyTheme.inkFillHover
            }
            return .clear
        }()

        return configuration.label
            .padding(.horizontal, horizontalPadding)
            .padding(.vertical, verticalPadding)
            .background(bg, in: RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            .contentShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            .scaleEffect(isPressed && !shouldReduceMotion ? pressedScale : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.12), value: effectiveHovered)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.08), value: isPressed)
            .onHover { isHovered = $0 }
    }
}

/// Circular Liquid Glass chrome button style (Inspector 28pt close, Expanded Sidebar 30pt Connect/Admin,
/// Narrow Rail 34pt tools):
/// - macOS 26+ (non-ReduceTransparency): `.glassEffect(.regular.interactive(), in: Circle())`
///   with hover foreground lift (`inkSecondary -> inkPrimary`) and pressed `inkFillPressed` + micro-scale.
/// - macOS 14–15 or Reduce Transparency: crisp circular `surfaceElevated` + `0.5pt hairlineDefault` fallback.
public struct FairyCircularGlassIconButtonStyle: ButtonStyle {
    public let size: CGFloat
    public let pressedScale: CGFloat

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var isEnabled

    public init(size: CGFloat = 30, pressedScale: CGFloat = 0.95) {
        self.size = size
        self.pressedScale = pressedScale
    }

    public func makeBody(configuration: Configuration) -> some View {
        let effectiveHovered = isHovered && isEnabled
        let isPressed = configuration.isPressed && isEnabled
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let shouldReduceTransparency = reduceTransparency || FairyAccessibility.shouldReduceTransparency
        let fg: Color = {
            if !isEnabled { return FairyTheme.inkMuted.opacity(0.55) }
            return (effectiveHovered || isPressed) ? FairyTheme.inkPrimary : FairyTheme.inkSecondary
        }()

        return Group {
            if #available(macOS 26.0, *), !shouldReduceTransparency {
                configuration.label
                    .foregroundStyle(fg)
                    .frame(width: size, height: size)
                    .background(
                        Circle()
                            .fill(
                                isPressed
                                    ? FairyTheme.inkFillPressed
                                    : (effectiveHovered ? FairyTheme.inkFillHover : Color.clear)
                            )
                    )
                    .glassEffect(isEnabled ? .regular.interactive() : .regular, in: Circle())
            } else {
                let baseFill = shouldReduceTransparency
                    ? FairyTheme.surfaceElevated
                    : FairyTheme.surfaceElevated.opacity(0.92)
                let stateOverlay: Color = isPressed
                    ? FairyTheme.inkFillPressed
                    : (effectiveHovered ? FairyTheme.inkFillHover : Color.clear)

                configuration.label
                    .foregroundStyle(fg)
                    .frame(width: size, height: size)
                    .background {
                        ZStack {
                            Circle().fill(baseFill)
                            Circle().fill(stateOverlay)
                        }
                    }
                    .overlay(
                        Circle()
                            .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                    )
            }
        }
        .contentShape(Circle())
        .scaleEffect(isPressed && !shouldReduceMotion ? pressedScale : 1.0)
        .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.12), value: effectiveHovered)
        .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.08), value: isPressed)
        .onHover { isHovered = $0 }
    }
}

// MARK: - Unified macOS 26+ Liquid Glass Capsule Segmented Control (.navigation & .card Surfaces)

/// Surface calibration tier for `FairyAdaptiveGlassSegmentedControl`.
/// Both tiers use 100% pure neutral gray (`R == G == B`) recessed tracks darker than their host
/// surface so the floating active Liquid Glass (or Reduce Transparency solid) capsule stands out
/// crisply in both Light and Dark modes without white-on-white or gray-on-gray washout.
public enum FairySegmentedControlSurface: Sendable {
    /// Navigation headers over `surfaceInspector` (`#F3F3F3 / #1C1C1C`) or `surfaceSettings` (`#F3F3F3 / #1A1A1A`).
    case navigation
    /// Grouped form rows inside `surfaceSettingsCard` (`#FFFFFF / #242424`).
    case card

    public var trackFill: Color {
        switch self {
        case .navigation: return FairyTheme.segmentedTrackNavigationFill
        case .card: return FairyTheme.segmentedTrackCardFill
        }
    }

    public var trackBorder: Color {
        switch self {
        case .navigation: return FairyTheme.segmentedTrackNavigationBorder
        case .card: return FairyTheme.segmentedTrackCardBorder
        }
    }

    public var trackFillNS: NSColor {
        switch self {
        case .navigation: return FairyTheme.segmentedTrackNavigationFillNS
        case .card: return FairyTheme.segmentedTrackCardFillNS
        }
    }

    public func activeGlassTint(colorScheme: ColorScheme, isPressed: Bool) -> Color? {
        switch (self, colorScheme) {
        case (.navigation, .light):
            return isPressed ? Color(.sRGB, white: 0, opacity: 0.08) : nil
        case (.navigation, .dark):
            return Color(.sRGB, white: 1, opacity: isPressed ? 0.12 : 0.06)
        case (.card, .light):
            return isPressed
                ? Color(.sRGB, white: 0, opacity: 0.06)
                : Color(.sRGB, white: 1, opacity: 0.45)
        case (.card, .dark):
            return Color(.sRGB, white: 1, opacity: isPressed ? 0.14 : 0.08)
        @unknown default:
            return nil
        }
    }
}

private struct FairyPreferSolidGlassForSoftwareSnapshotKey: EnvironmentKey {
    static let defaultValue: Bool = false
}

internal extension EnvironmentValues {
    /// Internal test-only hook allowing `NSView.cacheDisplay` (CPU software rasterizer, which cannot
    /// composite macOS 26 `SDFLayer`/`CABackdropLayer`) to render the isomorphic solid capsule track
    /// while live runtime and CALayer tests exercise native `GlassEffectContainer`.
    var fairyPreferSolidGlassForSoftwareSnapshot: Bool {
        get { self[FairyPreferSolidGlassForSoftwareSnapshotKey.self] }
        set { self[FairyPreferSolidGlassForSoftwareSnapshotKey.self] = newValue }
    }
}

/// Unified segmented control across navigation headers (`.navigation`) and grouped form cards (`.card`):
/// - macOS 26+ (non-ReduceTransparency): `GlassEffectContainer` + surface-calibrated recessed neutral
///   capsule track + `.glassEffect(..., in: Capsule())` and `.glassEffectID` applied directly to
///   `configuration.label` so `SDFPortalLayer` renders sharp `inkPrimary` text above `CABackdropLayer`.
/// - macOS 14–15 or Reduce Transparency: isomorphic solid `segmentedSolidActiveFill` capsule over the same
///   surface-calibrated recessed track with `0.5pt hairlineDefault` stroke and subtle lift shadow.
public struct FairyAdaptiveGlassSegmentedControl<Selection: Hashable>: View {
    public struct Segment: Identifiable {
        public let value: Selection
        public let title: String
        public var id: Selection { value }

        public init(value: Selection, title: String) {
            self.value = value
            self.title = title
        }
    }

    public let segments: [Segment]
    @Binding public var selection: Selection
    public let equalWidth: Bool
    public let controlHeight: CGFloat
    public let surface: FairySegmentedControlSurface
    internal let forceSolidFallbackForTesting: Bool

    @Namespace private var glassNamespace
    @State private var hoveredValue: Selection?
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var isEnabled
    @Environment(\.layoutDirection) private var layoutDirection
    @Environment(\.fairyPreferSolidGlassForSoftwareSnapshot) private var preferSolidGlassForSoftwareSnapshot

    public static func segmentHorizontalPadding(equalWidth: Bool) -> CGFloat {
        equalWidth ? 4 : 10
    }

    public init(
        segments: [Segment],
        selection: Binding<Selection>,
        equalWidth: Bool = true,
        controlHeight: CGFloat = 28,
        surface: FairySegmentedControlSurface = .navigation
    ) {
        self.segments = segments
        self._selection = selection
        self.equalWidth = equalWidth
        self.controlHeight = controlHeight
        self.surface = surface
        self.forceSolidFallbackForTesting = false
    }

    internal init(
        segments: [Segment],
        selection: Binding<Selection>,
        equalWidth: Bool = true,
        controlHeight: CGFloat = 28,
        surface: FairySegmentedControlSurface = .navigation,
        forceSolidFallbackForTesting: Bool
    ) {
        self.segments = segments
        self._selection = selection
        self.equalWidth = equalWidth
        self.controlHeight = controlHeight
        self.surface = surface
        self.forceSolidFallbackForTesting = forceSolidFallbackForTesting
    }

    public var body: some View {
        Group {
            if #available(macOS 26.0, *),
               !forceSolidFallbackForTesting,
               !preferSolidGlassForSoftwareSnapshot,
               !reduceTransparency && !FairyAccessibility.shouldReduceTransparency
            {
                liquidGlassSegmentedBody
            } else {
                solidCapsuleSegmentedBody
            }
        }
        .onMoveCommand(perform: handleMoveCommand)
    }

    internal static func adjacentSelection(
        in segments: [Segment],
        current: Selection,
        direction: MoveCommandDirection,
        layoutDirection: LayoutDirection = .leftToRight
    ) -> Selection? {
        guard !segments.isEmpty,
              let currentIndex = segments.firstIndex(where: { $0.value == current })
        else {
            return nil
        }
        let delta: Int
        switch direction {
        case .left:
            delta = (layoutDirection == .rightToLeft) ? 1 : -1
        case .right:
            delta = (layoutDirection == .rightToLeft) ? -1 : 1
        default:
            return nil
        }
        let nextIndex = min(max(currentIndex + delta, 0), segments.count - 1)
        guard nextIndex != currentIndex else { return nil }
        return segments[nextIndex].value
    }

    private func handleMoveCommand(_ direction: MoveCommandDirection) {
        guard isEnabled else { return }
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        guard let next = Self.adjacentSelection(
            in: segments,
            current: selection,
            direction: direction,
            layoutDirection: layoutDirection
        ) else {
            return
        }
        selectSegment(next, shouldReduceMotion: shouldReduceMotion)
    }

    private func segmentForeground(isSelected: Bool, isHovered: Bool) -> Color {
        if !isEnabled {
            return FairyTheme.inkMuted.opacity(0.55)
        }
        return (isSelected || isHovered) ? FairyTheme.inkPrimary : FairyTheme.inkSecondary
    }

    private func selectSegment(_ value: Selection, shouldReduceMotion: Bool) {
        guard isEnabled else { return }
        if shouldReduceMotion {
            selection = value
        } else {
            withAnimation(.spring(response: 0.28, dampingFraction: 0.84)) {
                selection = value
            }
        }
    }

    @ViewBuilder
    private func segmentLabel(
        title: String,
        isSelected: Bool,
        isHovered: Bool,
        horizontalPadding: CGFloat
    ) -> some View {
        Group {
            if equalWidth {
                Text(title)
                    .font(isSelected ? FairyTheme.Typography.caption12Medium : FairyTheme.Typography.caption12)
                    .foregroundStyle(segmentForeground(isSelected: isSelected, isHovered: isHovered))
                    .lineLimit(1)
                    .truncationMode(.tail)
            } else {
                ZStack {
                    // Reserve medium-weight intrinsic width so toggling selection causes 0pt horizontal jitter.
                    Text(title)
                        .font(FairyTheme.Typography.caption12Medium)
                        .lineLimit(1)
                        .hidden()
                        .accessibilityHidden(true)

                    Text(title)
                        .font(isSelected ? FairyTheme.Typography.caption12Medium : FairyTheme.Typography.caption12)
                        .foregroundStyle(segmentForeground(isSelected: isSelected, isHovered: isHovered))
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
            }
        }
        .padding(.horizontal, horizontalPadding)
        .frame(maxWidth: equalWidth ? .infinity : nil)
        .frame(height: max(22, controlHeight - 4))
        .contentShape(Capsule())
    }

    @available(macOS 26.0, *)
    private var liquidGlassSegmentedBody: some View {
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let horizontalPadding = Self.segmentHorizontalPadding(equalWidth: equalWidth)
        return GlassEffectContainer(spacing: 4) {
            HStack(spacing: 2) {
                ForEach(segments) { segment in
                    let isSelected = selection == segment.value
                    let isHovered = isEnabled && (hoveredValue == segment.value)

                    Button {
                        selectSegment(segment.value, shouldReduceMotion: shouldReduceMotion)
                    } label: {
                        segmentLabel(
                            title: segment.title,
                            isSelected: isSelected,
                            isHovered: isHovered,
                            horizontalPadding: horizontalPadding
                        )
                    }
                    .buttonStyle(
                        FairyGlassSegmentButtonStyle(
                            isSelected: isSelected,
                            isHovered: isHovered,
                            surface: surface,
                            namespace: glassNamespace
                        )
                    )
                    .onHover { hovering in
                        hoveredValue = hovering ? segment.value : (hoveredValue == segment.value ? nil : hoveredValue)
                    }
                    .accessibilityAddTraits(isSelected ? [.isSelected] : [])
                }
            }
            .padding(2)
            .frame(height: controlHeight)
            .background(surface.trackFill, in: Capsule())
            .overlay(
                Capsule()
                    .strokeBorder(surface.trackBorder, lineWidth: FairyTheme.hairlineWidth)
                    .allowsHitTesting(false)
            )
        }
    }

    private var solidCapsuleSegmentedBody: some View {
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let horizontalPadding = Self.segmentHorizontalPadding(equalWidth: equalWidth)
        return HStack(spacing: 2) {
            ForEach(segments) { segment in
                let isSelected = selection == segment.value
                let isHovered = isEnabled && (hoveredValue == segment.value)

                Button {
                    selectSegment(segment.value, shouldReduceMotion: shouldReduceMotion)
                } label: {
                    segmentLabel(
                        title: segment.title,
                        isSelected: isSelected,
                        isHovered: isHovered,
                        horizontalPadding: horizontalPadding
                    )
                }
                .buttonStyle(
                    FairySolidSegmentButtonStyle(
                        isSelected: isSelected,
                        isHovered: isHovered,
                        namespace: glassNamespace
                    )
                )
                .onHover { hovering in
                    hoveredValue = hovering ? segment.value : (hoveredValue == segment.value ? nil : hoveredValue)
                }
                .accessibilityAddTraits(isSelected ? [.isSelected] : [])
            }
        }
        .padding(2)
        .frame(height: controlHeight)
        .background(surface.trackFill, in: Capsule())
        .overlay(
            Capsule()
                .strokeBorder(surface.trackBorder, lineWidth: FairyTheme.hairlineWidth)
                .allowsHitTesting(false)
        )
    }
}

@available(macOS 26.0, *)
private struct FairyGlassSegmentButtonStyle: ButtonStyle {
    let isSelected: Bool
    let isHovered: Bool
    let surface: FairySegmentedControlSurface
    let namespace: Namespace.ID

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        let isPressed = configuration.isPressed && isEnabled
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let effectiveHovered = isHovered && isEnabled

        return Group {
            if isSelected {
                let baseGlass = isEnabled ? Glass.regular.interactive() : Glass.regular
                let activeTint = surface.activeGlassTint(
                    colorScheme: colorScheme,
                    isPressed: isPressed
                )
                let styledGlass = activeTint.map { baseGlass.tint($0) } ?? baseGlass
                let showsLightCardShadow = surface == .card && colorScheme == .light

                configuration.label
                    .glassEffect(styledGlass, in: Capsule())
                    .glassEffectID("fairy.glass.segment.active", in: namespace)
                    .shadow(
                        color: showsLightCardShadow ? Color.black.opacity(0.06) : .clear,
                        radius: showsLightCardShadow ? 1.5 : 0,
                        x: 0,
                        y: showsLightCardShadow ? 0.5 : 0
                    )
            } else {
                configuration.label
                    .background {
                        if isPressed {
                            Capsule().fill(FairyTheme.inkFillPressed)
                        } else if effectiveHovered {
                            Capsule().fill(FairyTheme.segmentedInactiveHover)
                        }
                    }
            }
        }
        .scaleEffect(isPressed && !shouldReduceMotion ? 0.97 : 1.0)
        .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.10), value: isPressed)
    }
}

private struct FairySolidSegmentButtonStyle: ButtonStyle {
    let isSelected: Bool
    let isHovered: Bool
    let namespace: Namespace.ID

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        let isPressed = configuration.isPressed && isEnabled
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let effectiveHovered = isHovered && isEnabled

        return configuration.label
            .background {
                if isSelected {
                    ZStack {
                        Capsule().fill(FairyTheme.segmentedSolidActiveFill)
                        if isPressed {
                            Capsule().fill(FairyTheme.inkFillPressed.opacity(0.35))
                        }
                    }
                    .overlay(
                        Capsule()
                            .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                    )
                    .shadow(color: Color.black.opacity(0.08), radius: 1.5, x: 0, y: 0.5)
                    .matchedGeometryEffect(id: "fairy.solid.segment.active", in: namespace)
                } else if isPressed {
                    Capsule().fill(FairyTheme.inkFillPressed)
                } else if effectiveHovered {
                    Capsule().fill(FairyTheme.segmentedInactiveHover)
                }
            }
            .scaleEffect(isPressed && !shouldReduceMotion ? 0.97 : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.10), value: isPressed)
    }
}

private struct FairySettingsCardSurfaceBridge: NSViewRepresentable {
    func makeNSView(context: Context) -> FairySettingsCardSurfaceNSView {
        FairySettingsCardSurfaceNSView()
    }

    func updateNSView(_ nsView: FairySettingsCardSurfaceNSView, context: Context) {
        nsView.applyCardSurfaceImmediatelyAndScheduleFallback()
    }
}

@MainActor
private final class FairySettingsCardSurfaceNSView: NSView {
    private struct ObservedContainerEntry {
        weak var view: NSView?
        let frameToken: NSObjectProtocol
        let sublayersObservation: NSKeyValueObservation
    }

    private var syncScheduled: Bool = false
    private nonisolated(unsafe) var observedEntries: [ObjectIdentifier: ObservedContainerEntry] = [:]

    override func hitTest(_ point: NSPoint) -> NSView? {
        nil
    }

    override func viewWillMove(toWindow newWindow: NSWindow?) {
        super.viewWillMove(toWindow: newWindow)
        if newWindow !== window {
            tearDownObservers()
        }
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        applyCardSurfaceImmediatelyAndScheduleFallback()
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyCardSurfaceImmediatelyAndScheduleFallback()
    }

    override func layout() {
        super.layout()
        applyCardSurfaceToEnclosingForm()
    }

    deinit {
        for entry in observedEntries.values {
            NotificationCenter.default.removeObserver(entry.frameToken)
        }
    }

    private func tearDownObservers() {
        for entry in observedEntries.values {
            NotificationCenter.default.removeObserver(entry.frameToken)
            entry.sublayersObservation.invalidate()
        }
        observedEntries.removeAll()
    }

    private func pruneDeadObservers() {
        let deadKeys = observedEntries.compactMap { key, entry in
            entry.view == nil ? key : nil
        }
        for key in deadKeys {
            if let removed = observedEntries.removeValue(forKey: key) {
                NotificationCenter.default.removeObserver(removed.frameToken)
                removed.sublayersObservation.invalidate()
            }
        }
    }

    private func resolvedFormRootView() -> NSView? {
        var cursor: NSView? = superview
        while let current = cursor {
            let typeName = String(describing: type(of: current))
            if typeName.contains("NSHostingView") {
                return current
            }
            cursor = current.superview
        }
        return superview
    }

    func applyCardSurfaceImmediatelyAndScheduleFallback() {
        applyCardSurfaceToEnclosingForm()
        scheduleCardSync()
    }

    func scheduleCardSync() {
        guard !syncScheduled else { return }
        syncScheduled = true
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.syncScheduled = false
            self.applyCardSurfaceToEnclosingForm()
        }
    }

    private func applyCardSurfaceToEnclosingForm() {
        pruneDeadObservers()
        guard let root = resolvedFormRootView() else { return }
        let appearance = effectiveAppearance
        paintGroupedFormCards(in: root, appearance: appearance)
    }

    private func observeContainerIfNeeded(_ view: NSView) {
        let oid = ObjectIdentifier(view)
        if let existing = observedEntries[oid], existing.view === view {
            return
        }
        if let stale = observedEntries.removeValue(forKey: oid) {
            NotificationCenter.default.removeObserver(stale.frameToken)
            stale.sublayersObservation.invalidate()
        }
        guard let layer = view.layer else { return }
        view.postsFrameChangedNotifications = true
        let frameToken = NotificationCenter.default.addObserver(
            forName: NSView.frameDidChangeNotification,
            object: view,
            queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated {
                self?.applyCardSurfaceToEnclosingForm()
            }
        }
        let sublayersObs = layer.observe(\.sublayers, options: [.new]) { [weak self] _, _ in
            Task { @MainActor [weak self] in
                self?.applyCardSurfaceToEnclosingForm()
            }
        }
        observedEntries[oid] = ObservedContainerEntry(
            view: view,
            frameToken: frameToken,
            sublayersObservation: sublayersObs
        )
    }

    private static func isNeutralGrayCGColor(_ cgColor: CGColor) -> Bool {
        guard let nsColor = NSColor(cgColor: cgColor)?.usingColorSpace(.sRGB) else {
            return false
        }
        let r = nsColor.redComponent
        let g = nsColor.greenComponent
        let b = nsColor.blueComponent
        return max(abs(r - g), abs(g - b), abs(r - b)) < 0.03
    }

    private func paintGroupedFormCards(in view: NSView, appearance: NSAppearance) {
        let typeName = String(describing: type(of: view))
        if typeName.contains("PlatformGroupContainer"),
           let sublayers = view.layer?.sublayers
        {
            observeContainerIfNeeded(view)
            let minCardWidth = max(120, min(view.bounds.width - 80, view.bounds.width * 0.85))
            appearance.performAsCurrentDrawingAppearance {
                let cardColor = FairyTheme.surfaceSettingsCardNS.cgColor
                let borderColor = FairyTheme.hairlineSubtleNS.cgColor
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                for layer in sublayers {
                    // macOS 26 Form(.grouped) draws each section card box as a plain neutral-gray CALayer
                    // spanning the container width with cornerRadius ~12pt behind CGDrawingLayer content.
                    // Never repaint pill/capsule tracks (e.g. `.card` segmented controls) where cornerRadius ~= height/2.
                    let isCapsulePill = layer.cornerRadius >= layer.frame.height * 0.45
                    if type(of: layer) == CALayer.self,
                       layer.cornerRadius >= 8,
                       !isCapsulePill,
                       layer.frame.width >= minCardWidth,
                       layer.frame.height > 16,
                       let existingBG = layer.backgroundColor,
                       Self.isNeutralGrayCGColor(existingBG)
                    {
                        layer.backgroundColor = cardColor
                        layer.borderWidth = FairyTheme.hairlineWidth
                        layer.borderColor = borderColor
                    }
                }
                CATransaction.commit()
            }
        }
        for subview in view.subviews {
            paintGroupedFormCards(in: subview, appearance: appearance)
        }
    }
}

// MARK: - Lightweight SwiftUI Window Titlebar Drag Surface

/// Transparent AppKit backdrop placed behind SwiftUI top chrome bars so dragging empty titlebar
/// space moves the window and double-clicking honors macOS `AppleActionOnDoubleClick`, without
/// ever intercepting clicks on foreground buttons or menus.
public struct WindowTitlebarDragOverlay: NSViewRepresentable {
    public init() {}

    public func makeNSView(context: Context) -> WindowTitlebarDragNSView {
        WindowTitlebarDragNSView()
    }

    public func updateNSView(_ nsView: WindowTitlebarDragNSView, context: Context) {}
}

@MainActor
public final class WindowTitlebarDragNSView: NSView {
    public override var mouseDownCanMoveWindow: Bool { true }

    public override func mouseDown(with event: NSEvent) {
        guard let window else {
            super.mouseDown(with: event)
            return
        }
        if event.clickCount == 2 {
            let action = UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick") ?? "Maximize"
            switch action {
            case "Minimize":
                window.miniaturize(nil)
            case "None":
                break
            default:
                if window.styleMask.contains(.resizable) {
                    window.zoom(nil)
                }
            }
            return
        }
        window.performDrag(with: event)
    }
}

/// Invisible, non-interactive AppKit geometry anchor attached via `.background(...)` to top-bar
/// SwiftUI controls so tests can deterministically verify exact window-space vertical alignment
/// against AppKit traffic lights (`standardWindowButton(.closeButton)`) across macOS 14/15/26.
struct TopBarLayoutAnchorView: NSViewRepresentable {
    let id: String

    func makeNSView(context: Context) -> TopBarLayoutAnchorNSView {
        TopBarLayoutAnchorNSView(anchorID: id)
    }

    func updateNSView(_ nsView: TopBarLayoutAnchorNSView, context: Context) {
        nsView.anchorID = id
    }
}

@MainActor
final class TopBarLayoutAnchorNSView: NSView {
    var anchorID: String

    init(anchorID: String) {
        self.anchorID = anchorID
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func hitTest(_ point: NSPoint) -> NSView? { nil }
    override func isAccessibilityElement() -> Bool { false }
}
