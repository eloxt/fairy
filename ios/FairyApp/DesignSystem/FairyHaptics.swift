import UIKit

/// Pre-warmed `@MainActor` haptics singleton avoiding first-tap Taptic Engine latency.
/// Immediately re-prepares each generator after firing (`fairy-ios-ui-spec-v1-0.md` §一.3).
@MainActor
public enum FairyHaptics {
    /// Global user preference controlling haptic feedback (persisted by `AppSessionController`).
    public static var isEnabled: Bool = true

    private static let selectionGenerator: UISelectionFeedbackGenerator = {
        let gen = UISelectionFeedbackGenerator()
        gen.prepare()
        return gen
    }()

    private static var impactGenerators: [UIImpactFeedbackGenerator.FeedbackStyle: UIImpactFeedbackGenerator] = [:]

    private static let notificationGenerator: UINotificationFeedbackGenerator = {
        let gen = UINotificationFeedbackGenerator()
        gen.prepare()
        return gen
    }()

    public static func warmUp() {
        guard isEnabled else { return }
        selectionGenerator.prepare()
        notificationGenerator.prepare()
        for style: UIImpactFeedbackGenerator.FeedbackStyle in [.light, .medium, .rigid] {
            impactGenerator(for: style).prepare()
        }
    }

    public static func selection() {
        guard isEnabled else { return }
        selectionGenerator.selectionChanged()
        selectionGenerator.prepare()
    }

    public static func impact(_ style: UIImpactFeedbackGenerator.FeedbackStyle = .medium) {
        guard isEnabled else { return }
        let generator = impactGenerator(for: style)
        generator.impactOccurred()
        generator.prepare()
    }

    public static func light() {
        impact(.light)
    }

    public static func medium() {
        impact(.medium)
    }

    public static func success() {
        notify(.success)
    }

    public static func warning() {
        notify(.warning)
    }

    public static func error() {
        notify(.error)
    }

    public static func notify(_ type: UINotificationFeedbackGenerator.FeedbackType) {
        guard isEnabled else { return }
        notificationGenerator.notificationOccurred(type)
        notificationGenerator.prepare()
    }

    private static func impactGenerator(for style: UIImpactFeedbackGenerator.FeedbackStyle) -> UIImpactFeedbackGenerator {
        if let existing = impactGenerators[style] {
            return existing
        }
        let created = UIImpactFeedbackGenerator(style: style)
        created.prepare()
        impactGenerators[style] = created
        return created
    }
}
