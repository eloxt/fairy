import FairyCore
import SwiftUI
import UIKit

/// Exact swipe-to-quote gesture metrics from `fairy-ios-ui-spec-v1-0.md` §三.2 & Alma `SwipeReply` pattern.
public enum SwipeReplyMetrics {
    public static let edgeExclusion: CGFloat = 28
    public static let activationSlop: CGFloat = 12
    public static let horizontalSlopeRatio: CGFloat = 1.35
    public static let triggerThreshold: CGFloat = 52
    public static let disarmThreshold: CGFloat = 44
    public static let maxTranslation: CGFloat = 68
    public static let badgeSize: CGFloat = 32

    /// Rubber-band capped left-drag translation (negative values represent dragging left).
    public static func clampedLeftTranslation(_ rawX: CGFloat) -> CGFloat {
        guard rawX < 0 else { return 0 }
        let mag = abs(rawX)
        if mag <= triggerThreshold {
            return -mag
        }
        let excess = mag - triggerThreshold
        let damped = triggerThreshold + (maxTranslation - triggerThreshold) * (1.0 - exp(-excess / 42.0))
        return -min(maxTranslation, damped)
    }
}

/// Wraps a chat message bubble with native UIKit left-swipe-to-reply that yields cleanly to
/// vertical scrolling and iOS back-swipe navigation (`edgeExclusion = 28pt`).
/// Enforces INV-9: the underlying UIKit gesture host overlay strictly carries `.allowsHitTesting(false)`.
public struct SwipeReplyRowWrapper<Content: View>: View {
    public let isEnabled: Bool
    public let onTriggerReply: () -> Void
    @ViewBuilder public let content: () -> Content

    @State private var translationX: CGFloat = 0
    @State private var isArmed: Bool = false

    public init(
        isEnabled: Bool = true,
        onTriggerReply: @escaping () -> Void,
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.isEnabled = isEnabled
        self.onTriggerReply = onTriggerReply
        self.content = content
    }

    public var body: some View {
        ZStack(alignment: .trailing) {
            if translationX < -4 {
                let progress = min(1.0, abs(translationX) / SwipeReplyMetrics.triggerThreshold)
                Image(systemName: "arrowshape.turn.up.left.fill")
                    .font(.system(size: 13, weight: .semibold))
                    .foregroundStyle(isArmed ? MonochromeTokens.accentText : MonochromeTokens.inkSecondary)
                    .frame(width: SwipeReplyMetrics.badgeSize, height: SwipeReplyMetrics.badgeSize)
                    .background(
                        Circle().fill(isArmed ? MonochromeTokens.accentPrimary : MonochromeTokens.surfaceSecondary)
                    )
                    .scaleEffect(0.75 + 0.25 * progress)
                    .opacity(Double(progress))
                    .padding(.trailing, 8)
            }

            content()
                .offset(x: translationX)
        }
        .background {
            if isEnabled {
                SwipeReplyGestureInstaller(
                    onUpdate: { dx, armed in
                        translationX = dx
                        if armed != isArmed {
                            isArmed = armed
                            if armed {
                                FairyHaptics.light()
                            }
                        }
                    },
                    onEnd: { committed in
                        withAnimation(MonochromeTokens.interactiveSpring) {
                            translationX = 0
                            isArmed = false
                        }
                        if committed {
                            onTriggerReply()
                        }
                    }
                )
                .allowsHitTesting(false)
            }
        }
    }
}

private struct SwipeReplyGestureInstaller: UIViewRepresentable {
    let onUpdate: (CGFloat, Bool) -> Void
    let onEnd: (Bool) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(onUpdate: onUpdate, onEnd: onEnd)
    }

    func makeUIView(context: Context) -> SwipeReplyAnchorView {
        let view = SwipeReplyAnchorView()
        view.backgroundColor = .clear
        view.isUserInteractionEnabled = false
        view.onAttach = { [weak coordinator = context.coordinator] host in
            coordinator?.attach(to: host)
        }
        return view
    }

    func updateUIView(_ uiView: SwipeReplyAnchorView, context: Context) {
        context.coordinator.onUpdate = onUpdate
        context.coordinator.onEnd = onEnd
    }

    static func dismantleUIView(_ uiView: SwipeReplyAnchorView, coordinator: Coordinator) {
        coordinator.detach()
    }

    @MainActor
    final class Coordinator: NSObject, UIGestureRecognizerDelegate {
        var onUpdate: (CGFloat, Bool) -> Void
        var onEnd: (Bool) -> Void

        private weak var attachedView: UIView?
        private var panRecognizer: UIPanGestureRecognizer?
        private var isTrackingHorizontal = false
        private var armed = false

        init(onUpdate: @escaping (CGFloat, Bool) -> Void, onEnd: @escaping (Bool) -> Void) {
            self.onUpdate = onUpdate
            self.onEnd = onEnd
        }

        func attach(to view: UIView) {
            guard attachedView !== view else { return }
            detach()
            let pan = UIPanGestureRecognizer(target: self, action: #selector(handlePan(_:)))
            pan.delegate = self
            pan.cancelsTouchesInView = false
            view.addGestureRecognizer(pan)
            attachedView = view
            panRecognizer = pan
        }

        func detach() {
            if let pan = panRecognizer, let view = attachedView {
                view.removeGestureRecognizer(pan)
            }
            panRecognizer = nil
            attachedView = nil
        }

        func gestureRecognizerShouldBegin(_ gestureRecognizer: UIGestureRecognizer) -> Bool {
            guard let pan = gestureRecognizer as? UIPanGestureRecognizer,
                  let view = pan.view else {
                return false
            }
            let start = pan.location(in: view)
            let screenWidth = view.window?.bounds.width ?? view.bounds.width
            // Exclude left/right system edge swipes (back-swipe protection).
            if start.x < SwipeReplyMetrics.edgeExclusion || start.x > (screenWidth - SwipeReplyMetrics.edgeExclusion) {
                return false
            }
            let velocity = pan.velocity(in: view)
            guard velocity.x < 0 else { return false }
            return abs(velocity.x) >= abs(velocity.y) * SwipeReplyMetrics.horizontalSlopeRatio
        }

        func gestureRecognizer(
            _ gestureRecognizer: UIGestureRecognizer,
            shouldRecognizeSimultaneouslyWith otherGestureRecognizer: UIGestureRecognizer
        ) -> Bool {
            !isTrackingHorizontal
        }

        @objc private func handlePan(_ pan: UIPanGestureRecognizer) {
            guard let view = pan.view else { return }
            let translation = pan.translation(in: view)
            switch pan.state {
            case .began:
                isTrackingHorizontal = false
                armed = false

            case .changed:
                if !isTrackingHorizontal {
                    if abs(translation.x) >= SwipeReplyMetrics.activationSlop,
                       translation.x < 0,
                       abs(translation.x) >= abs(translation.y) * SwipeReplyMetrics.horizontalSlopeRatio {
                        isTrackingHorizontal = true
                    } else {
                        return
                    }
                }
                let clamped = SwipeReplyMetrics.clampedLeftTranslation(translation.x)
                let mag = abs(clamped)
                if !armed && mag >= SwipeReplyMetrics.triggerThreshold {
                    armed = true
                } else if armed && mag < SwipeReplyMetrics.disarmThreshold {
                    armed = false
                }
                onUpdate(clamped, armed)

            case .ended:
                let shouldCommit = isTrackingHorizontal && armed
                isTrackingHorizontal = false
                armed = false
                onEnd(shouldCommit)

            case .cancelled, .failed:
                isTrackingHorizontal = false
                armed = false
                onEnd(false)

            default:
                break
            }
        }
    }
}

private final class SwipeReplyAnchorView: UIView {
    var onAttach: ((UIView) -> Void)?

    override func didMoveToSuperview() {
        super.didMoveToSuperview()
        attachToNearestCellOrSuperview()
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        attachToNearestCellOrSuperview()
    }

    private func attachToNearestCellOrSuperview() {
        var cursor: UIView? = superview
        while let current = cursor {
            if current is UICollectionViewCell {
                onAttach?(current)
                return
            }
            cursor = current.superview
        }
        if let superview {
            onAttach?(superview)
        }
    }
}
