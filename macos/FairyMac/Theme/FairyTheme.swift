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
    // MARK: - Four-Layer Native Depth Surfaces (NSColor)

    /// Layer 1 solid fallback when `NSWorkspace.shared.accessibilityDisplayShouldReduceTransparency` is enabled.
    public static let surfaceSidebarFallbackNS = dynamicColor(name: "surfaceSidebarFallback", light: 0xF3F3F5, dark: 0x0F0F10)
    /// Layer 2 main chat canvas and authentication surface.
    public static let surfaceCanvasNS = dynamicColor(name: "surfaceCanvas", light: 0xFFFFFF, dark: 0x141414)
    /// Layer 3 right inspector, settings canvas, and modal scroll surface.
    public static let surfaceInspectorNS = dynamicColor(name: "surfaceInspector", light: 0xF5F5F7, dark: 0x161617)
    /// Layer 4 elevated cards, controls, inputs, popovers, and floating surfaces.
    public static let surfaceElevatedNS = dynamicColor(name: "surfaceElevated", light: 0xFFFFFF, dark: 0x1F1F21)
    /// Recessed shallow well for sub-panels, shortcut keycaps, and gentle guidance strips.
    public static let modalWellNS = dynamicColor(name: "modalWell", light: 0xF5F5F7, dark: 0x161617)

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

    // MARK: - Three-Tier Monochrome Text

    public static let inkPrimaryNS = dynamicColor(name: "inkPrimary", light: 0x171717, dark: 0xF2F2F2)
    public static let inkSecondaryNS = dynamicColor(name: "inkSecondary", light: 0x525257, dark: 0xAEAEB2)
    public static let inkMutedNS = dynamicColor(name: "inkMuted", light: 0x86868B, dark: 0x7A7A80)

    // MARK: - Primary Monochrome Accent & Inverted Text

    public static let accentPrimaryNS = dynamicColor(name: "accentPrimary", light: 0x171717, dark: 0xF2F2F2)
    public static let accentTextNS = dynamicColor(name: "accentText", light: 0xFFFFFF, dark: 0x141414)

    // MARK: - Chat Bubbles & Code Surfaces

    public static let assistantBubbleNS = dynamicColor(name: "assistantBubble", light: 0xF3F3F5, dark: 0x202023)
    public static let codeBlockBgNS = dynamicColor(name: "codeBlockBg", light: 0xFAFAFC, dark: 0x1B1B1E)
    public static let inlineCodeNS = dynamicRGBA(
        name: "inlineCode",
        light: (0, 0, 0, 0.06),
        dark: (1, 1, 1, 0.10)
    )

    // MARK: - Strict Semantic Whitelist (Danger / Warning / Success)

    public static let semanticDangerNS = dynamicColor(name: "semanticDanger", light: 0xDC2626, dark: 0xFF6961)
    public static let semanticDangerSoftNS = dynamicRGBA(
        name: "semanticDangerSoft",
        light: (0xDC / 255.0, 0x26 / 255.0, 0x26 / 255.0, 0.09),
        dark: (0xFF / 255.0, 0x69 / 255.0, 0x61 / 255.0, 0.15)
    )

    public static let semanticWarningNS = dynamicColor(name: "semanticWarning", light: 0xD97706, dark: 0xFBBF24)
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

    // MARK: - V6.3 Focus Ring Tokens (Pure Monochrome + Danger)

    public static let focusRingStrokeNS = dynamicColor(name: "focusRingStroke", light: 0x171717, dark: 0xF2F2F2)
    public static let focusRingHaloNS = dynamicRGBA(
        name: "focusRingHalo",
        light: (23.0 / 255.0, 23.0 / 255.0, 23.0 / 255.0, 0.10),
        dark: (242.0 / 255.0, 242.0 / 255.0, 242.0 / 255.0, 0.14)
    )
    public static let focusRingDangerHaloNS = dynamicRGBA(
        name: "focusRingDangerHalo",
        light: (0xDC / 255.0, 0x26 / 255.0, 0x26 / 255.0, 0.14),
        dark: (0xFF / 255.0, 0x69 / 255.0, 0x61 / 255.0, 0.18)
    )

    // MARK: - SwiftUI Color Bridge

    public static var surfaceSidebarFallback: Color { Color(nsColor: surfaceSidebarFallbackNS) }
    public static var surfaceCanvas: Color { Color(nsColor: surfaceCanvasNS) }
    public static var surfaceInspector: Color { Color(nsColor: surfaceInspectorNS) }
    public static var surfaceElevated: Color { Color(nsColor: surfaceElevatedNS) }
    public static var modalWell: Color { Color(nsColor: modalWellNS) }

    public static var hairlineSubtle: Color { Color(nsColor: hairlineSubtleNS) }
    public static var hairlineDefault: Color { Color(nsColor: hairlineDefaultNS) }
    public static var hairlineStrong: Color { Color(nsColor: hairlineStrongNS) }

    public static var inkFillHover: Color { Color(nsColor: inkFillHoverNS) }
    public static var inkFillSelected: Color { Color(nsColor: inkFillSelectedNS) }
    public static var inkFillPressed: Color { Color(nsColor: inkFillPressedNS) }

    public static var inkPrimary: Color { Color(nsColor: inkPrimaryNS) }
    public static var inkSecondary: Color { Color(nsColor: inkSecondaryNS) }
    public static var inkMuted: Color { Color(nsColor: inkMutedNS) }

    public static var accentPrimary: Color { Color(nsColor: accentPrimaryNS) }
    public static var accentText: Color { Color(nsColor: accentTextNS) }

    public static var assistantBubble: Color { Color(nsColor: assistantBubbleNS) }
    public static var codeBlockBg: Color { Color(nsColor: codeBlockBgNS) }
    public static var inlineCode: Color { Color(nsColor: inlineCodeNS) }

    public static var semanticDanger: Color { Color(nsColor: semanticDangerNS) }
    public static var semanticDangerSoft: Color { Color(nsColor: semanticDangerSoftNS) }
    public static var semanticWarning: Color { Color(nsColor: semanticWarningNS) }
    public static var semanticWarningSoft: Color { Color(nsColor: semanticWarningSoftNS) }
    public static var semanticSuccess: Color { Color(nsColor: semanticSuccessNS) }
    public static var semanticSuccessSoft: Color { Color(nsColor: semanticSuccessSoftNS) }

    public static var focusRingStroke: Color { Color(nsColor: focusRingStrokeNS) }
    public static var focusRingHalo: Color { Color(nsColor: focusRingHaloNS) }
    public static var focusRingDangerHalo: Color { Color(nsColor: focusRingDangerHaloNS) }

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
        public static let focusRingLineWidth: CGFloat = 1.5
        public static let focusRingHaloRadius: CGFloat = 2.75
        public static let focusRingAnimationDuration: Double = 0.14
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

// MARK: - V6.3 Pure Monochrome 1.5pt Zero-Jitter Focus Ring

public struct FairyFocusRingModifier: ViewModifier {
    public let isFocused: Bool
    public let cornerRadius: CGFloat
    public let isError: Bool
    public let isFloatingCapsule: Bool

    @Environment(\.accessibilityReduceMotion) private var envReduceMotion

    private var strokeColor: Color {
        if isError {
            return FairyTheme.semanticDanger
        }
        return FairyTheme.focusRingStroke
    }

    private var haloColor: Color {
        if isError {
            return FairyTheme.focusRingDangerHalo
        }
        return FairyTheme.focusRingHalo
    }

    private var reduceMotion: Bool {
        envReduceMotion || FairyAccessibility.shouldReduceMotion
    }

    public func body(content: Content) -> some View {
        let showRing = isFocused || isError
        let shape = RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)

        content
            .focusEffectDisabled()
            .overlay(
                shape
                    .strokeBorder(strokeColor, lineWidth: FairyTheme.Metrics.focusRingLineWidth)
                    .opacity(showRing ? 1.0 : 0.0)
                    .allowsHitTesting(false)
            )
            .shadow(
                color: showRing ? haloColor : .clear,
                radius: showRing ? FairyTheme.Metrics.focusRingHaloRadius : 0,
                x: 0,
                y: 0
            )
            .shadow(
                color: isFloatingCapsule ? Color.black.opacity(0.08) : .clear,
                radius: isFloatingCapsule ? 10 : 0,
                x: 0,
                y: isFloatingCapsule ? 4 : 0
            )
            .shadow(
                color: isFloatingCapsule ? Color.black.opacity(0.05) : .clear,
                radius: isFloatingCapsule ? 2 : 0,
                x: 0,
                y: isFloatingCapsule ? 1 : 0
            )
            .animation(
                reduceMotion ? nil : .easeOut(duration: FairyTheme.Metrics.focusRingAnimationDuration),
                value: showRing
            )
    }
}

public extension View {
    /// Applies Fairy V6.3 pure monochrome `1.5pt` zero-jitter focus ring.
    /// Never modifies layout dimensions or padding (`0pt` displacement).
    func fairyFocusRing(
        isFocused: Bool,
        cornerRadius: CGFloat,
        isError: Bool = false,
        isFloatingCapsule: Bool = false
    ) -> some View {
        modifier(
            FairyFocusRingModifier(
                isFocused: isFocused,
                cornerRadius: cornerRadius,
                isError: isError,
                isFloatingCapsule: isFloatingCapsule
            )
        )
    }

    /// Enforces tabular monospaced digits across all numeric readouts.
    func fairyMonospacedDigits() -> some View {
        self.monospacedDigit()
    }
}

// MARK: - Layer 1 Native Sidebar Material with Reduce Transparency Fallback

/// Native AppKit `NSVisualEffectView(.sidebar, .behindWindow)` that dynamically reacts
/// to `@Environment(\.accessibilityReduceTransparency)` and Light/Dark appearance switches
/// without freezing a static `cgColor`.
public struct FairySidebarVisualEffectBackground: View {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    public init() {}

    public var body: some View {
        if reduceTransparency {
            FairyTheme.surfaceSidebarFallback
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

// MARK: - Unified Monochrome Switch Style

/// Crisp pure-monochrome switch replacing inconsistent macOS 26 system `AccentColor` toggle rendering.
/// Delivers unmistakable ON vs OFF contrast in both Light and Dark appearances across Inspector,
/// Connections, and Settings, while honoring `ReduceMotion`.
public struct FairySwitchToggleStyle: ToggleStyle {
    @Environment(\.accessibilityReduceMotion) private var envReduceMotion
    @Environment(\.isEnabled) private var isEnabled

    public static let accessibilityTraitsForTesting: AccessibilityTraits = .isToggle

    /// When `false` (default), renders only the compact monochrome switch capsule so rows that
    /// render their own left-aligned title + `.labelsHidden()` + `.accessibilityLabel(...)` never
    /// duplicate text beside the toggle. Set `true` for standalone labeled toggles.
    public let showsLabel: Bool

    public init(showsLabel: Bool = false) {
        self.showsLabel = showsLabel
    }

    private var reduceMotion: Bool {
        envReduceMotion || FairyAccessibility.shouldReduceMotion
    }

    public func makeBody(configuration: Configuration) -> some View {
        let isOn = configuration.isOn
        let toggleAction: () -> Void = {
            guard isEnabled else { return }
            if reduceMotion {
                configuration.isOn.toggle()
            } else {
                withAnimation(.easeOut(duration: 0.15)) {
                    configuration.isOn.toggle()
                }
            }
        }

        let switchCapsule = ZStack(alignment: isOn ? .trailing : .leading) {
            Capsule(style: .continuous)
                .fill(isOn ? FairyTheme.accentPrimary : FairyTheme.switchOffTrack)
                .overlay(
                    Capsule(style: .continuous)
                        .strokeBorder(
                            isOn ? Color.clear : FairyTheme.hairlineDefault,
                            lineWidth: FairyTheme.hairlineWidth
                        )
                )
                .frame(width: 32, height: 18)

            Circle()
                .fill(isOn ? FairyTheme.accentText : FairyTheme.switchOffThumb)
                .shadow(color: Color.black.opacity(0.16), radius: 1.5, x: 0, y: 0.5)
                .frame(width: 14, height: 14)
                .padding(2)
        }
        .contentShape(Rectangle())
        .opacity(isEnabled ? 1.0 : 0.45)

        Group {
            if showsLabel {
                HStack(spacing: 8) {
                    configuration.label
                    Button(action: toggleAction) {
                        switchCapsule
                    }
                    .buttonStyle(.plain)
                    .accessibilityHidden(true)
                }
                .accessibilityElement(children: .combine)
            } else {
                Button(action: toggleAction) {
                    switchCapsule
                }
                .buttonStyle(.plain)
                .accessibilityElement(children: .ignore)
            }
        }
        .accessibilityRemoveTraits(.isButton)
        .accessibilityAddTraits(.isToggle)
        .accessibilityValue(isOn ? "1" : "0")
        .accessibilityAction {
            toggleAction()
        }
    }
}

public extension FairyTheme {
    /// Off-state capsule track for `FairySwitchToggleStyle` (clear silhouette in Light & Dark).
    static let switchOffTrackNS: NSColor = dynamicRGBA(
        name: "switchOffTrack",
        light: (0.0, 0.0, 0.0, 0.16),
        dark: (1.0, 1.0, 1.0, 0.22)
    )
    static var switchOffTrack: Color { Color(nsColor: switchOffTrackNS) }

    /// Off-state thumb color for `FairySwitchToggleStyle`.
    static let switchOffThumbNS: NSColor = dynamicColor(
        name: "switchOffThumb",
        light: 0xFFFFFF,
        dark: 0xE5E5E7
    )
    static var switchOffThumb: Color { Color(nsColor: switchOffThumbNS) }

    /// High-contrast disabled primary button surface (`>= 4.5:1` with `disabledButtonForegroundNS` in Light & Dark).
    static let disabledButtonBackgroundNS: NSColor = dynamicColor(
        name: "disabledButtonBackground",
        light: 0xECECEC,
        dark: 0x2C2C2E
    )
    static var disabledButtonBackground: Color { Color(nsColor: disabledButtonBackgroundNS) }

    /// High-contrast disabled primary button foreground (never double-dimmed by SwiftUI `.disabled`).
    static let disabledButtonForegroundNS: NSColor = dynamicColor(
        name: "disabledButtonForeground",
        light: 0x636368,
        dark: 0x98989D
    )
    static var disabledButtonForeground: Color { Color(nsColor: disabledButtonForegroundNS) }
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
