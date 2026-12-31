import FairyCore
import SwiftUI
import UIKit

/// User-selectable color appearance preference (`system` / `light` / `dark`).
/// Applied strictly through `UIWindow.overrideUserInterfaceStyle` (NEVER SwiftUI `.preferredColorScheme`,
/// preventing the Alma `PM-354` stuck-system-appearance bug).
public enum FairyAppearancePreference: String, CaseIterable, Sendable, Codable, Equatable, Hashable, Identifiable {
    case system = "system"
    case light = "light"
    case dark = "dark"

    public var id: String { rawValue }

    public var userInterfaceStyle: UIUserInterfaceStyle {
        switch self {
        case .system: return .unspecified
        case .light: return .light
        case .dark: return .dark
        }
    }

    public func displayTitle(locale: String? = nil) -> String {
        switch self {
        case .system: return FairyL10n.string("appearance.option.system", locale: locale)
        case .light: return FairyL10n.string("appearance.option.light", locale: locale)
        case .dark: return FairyL10n.string("appearance.option.dark", locale: locale)
        }
    }
}

public extension Notification.Name {
    /// Posted on the main actor whenever `WindowAppearanceController.apply(_:to:)` updates
    /// window `overrideUserInterfaceStyle` so SwiftMath-backed views can invalidate and rebuild.
    static let fairyWindowAppearanceDidChange = Notification.Name("com.fairy.app.windowAppearanceDidChange")
}

/// Applies `FairyAppearancePreference` directly to `UIWindow.overrideUserInterfaceStyle`
/// across all connected `UIWindowScene` windows (Alma `PM-354`).
@MainActor
public enum WindowAppearanceController {
    public private(set) static var currentStyle: UIUserInterfaceStyle = .unspecified

    public static func apply(_ preference: FairyAppearancePreference, to window: UIWindow? = nil) {
        let style = preference.userInterfaceStyle
        let changed = currentStyle != style
        currentStyle = style
        if let window {
            window.overrideUserInterfaceStyle = style
        }
        for scene in UIApplication.shared.connectedScenes {
            guard let windowScene = scene as? UIWindowScene else { continue }
            for sceneWindow in windowScene.windows {
                sceneWindow.overrideUserInterfaceStyle = style
            }
        }
        if changed {
            NotificationCenter.default.post(
                name: .fairyWindowAppearanceDidChange,
                object: nil,
                userInfo: ["style": style.rawValue]
            )
        }
    }
}

/// Invisible SwiftUI bridge that applies `FairyAppearancePreference` to the host `UIWindow`
/// both immediately on mount (`didMoveToWindow`) and whenever the preference changes.
public struct WindowAppearanceAnchor: UIViewRepresentable {
    public let preference: FairyAppearancePreference

    public init(preference: FairyAppearancePreference) {
        self.preference = preference
    }

    public func makeUIView(context: Context) -> AppearanceAnchorView {
        let view = AppearanceAnchorView(preference: preference)
        view.isUserInteractionEnabled = false
        view.backgroundColor = .clear
        return view
    }

    public func updateUIView(_ uiView: AppearanceAnchorView, context: Context) {
        uiView.preference = preference
        WindowAppearanceController.apply(preference, to: uiView.window)
    }

    public final class AppearanceAnchorView: UIView {
        var preference: FairyAppearancePreference

        init(preference: FairyAppearancePreference) {
            self.preference = preference
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) {
            fatalError("init(coder:) has not been implemented")
        }

        public override func didMoveToWindow() {
            super.didMoveToWindow()
            WindowAppearanceController.apply(preference, to: window)
        }
    }
}
