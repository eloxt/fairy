import SwiftUI

/// Native frosted material surface with 0.5pt hairline stroke and safe iOS 26.1+ glass enhancement.
/// Strictly guards `.glassEffect` behind `#available(iOS 26.1, *)` + `AnyView` type erasure
/// to avoid iOS 26.0 opaque metadata runtime crashes (`fairy-ios-ui-spec-v1-0.md` §一.3).
public enum FairyGlassWeight: Sendable {
    case ultraThin
    case regular
}

private struct FairyGlassSurfaceModifier<S: InsettableShape>: ViewModifier {
    let shape: S
    let weight: FairyGlassWeight
    let showShadow: Bool
    @Environment(\.colorScheme) private var colorScheme

    func body(content: Content) -> some View {
        content
            .background {
                shape
                    .fill(weight == .ultraThin ? AnyShapeStyle(.ultraThinMaterial) : AnyShapeStyle(.regularMaterial))
                    .overlay {
                        shape.strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                    }
                    .shadow(
                        color: showShadow ? Color.black.opacity(colorScheme == .dark ? 0.34 : 0.08) : .clear,
                        radius: showShadow ? 8 : 0,
                        x: 0,
                        y: showShadow ? 3 : 0
                    )
            }
    }
}

public extension View {
    func fairyGlassSurface<S: InsettableShape>(
        _ shape: S,
        weight: FairyGlassWeight = .ultraThin,
        shadow: Bool = false
    ) -> AnyView {
        #if swift(>=6.2)
        if #available(iOS 26.1, *) {
            return AnyView(
                self
                    .glassEffect(.regular, in: shape)
                    .overlay {
                        shape.strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                    }
            )
        }
        #endif
        return AnyView(modifier(FairyGlassSurfaceModifier(shape: shape, weight: weight, showShadow: shadow)))
    }

    /// Pressable monochrome feedback button styling (`spring(0.18, 0.92)`, scale `0.96`).
    func fairyCardSurface(cornerRadius: CGFloat = 16) -> some View {
        self
            .background(
                RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                    .fill(MonochromeTokens.surfaceElevated)
            )
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                    .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
            )
    }
}

public struct FairyPressableButtonStyle: ButtonStyle {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init() {}

    public func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .scaleEffect(configuration.isPressed && !reduceMotion ? 0.96 : 1.0)
            .opacity(configuration.isPressed ? 0.82 : 1.0)
            .animation(MonochromeTokens.pressSpring, value: configuration.isPressed)
    }
}
