import FairyCore
import SwiftUI
import UIKit

/// Full-width `"按住 说话"` bar (`height: 40pt`, `Radius 20`) mounted inside the chat composer dock.
///
/// Uses a `UIViewRepresentable` + `UILongPressGestureRecognizer` (`minimumPressDuration = 0.12s`,
/// `allowableMovement = .greatestFiniteMagnitude`) so touch tracking stays uninterrupted while the
/// top-level overlay `UIWindow` appears and never conflicts with list scrolling or edge swipe-back.
/// Automatically falls back to single-tap dictation controls when VoiceOver is running (AC-14).
public struct HoldToTalkBarView: View {
    /// Unified 28pt left-edge exclusion zone aligned 1:1 with `DrawerRootView` edge pan (`P2-4`).
    public static let leftEdgeExclusionWidth: CGFloat = 28

    @ObservedObject public var controller: HoldToTalkController
    @Environment(\.accessibilityVoiceOverEnabled) private var voiceOverEnabled
    @Environment(\.locale) private var environmentLocale

    public init(controller: HoldToTalkController) {
        self.controller = controller
    }

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    private var isVoiceOverActive: Bool {
        voiceOverEnabled || UIAccessibility.isVoiceOverRunning
    }

    public var body: some View {
        if isVoiceOverActive {
            voiceOverFallbackBar
        } else {
            ZStack {
                RoundedRectangle(cornerRadius: 20, style: .continuous)
                    .fill(controller.isOverlayPresented ? MonochromeTokens.hairlineDefault : MonochromeTokens.surfaceSecondary)
                    .overlay(
                        RoundedRectangle(cornerRadius: 20, style: .continuous)
                            .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: 0.5)
                    )

                Text(
                    FairyL10n.string(
                        controller.isOverlayPresented ? "voice.release_to_finish" : "voice.hold_to_talk",
                        locale: localeCode
                    )
                )
                    .font(.system(size: 15, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)

                HoldToTalkGestureSurface(
                    onBegan: { controller.handleLongPressBegan() },
                    onChanged: { point in controller.handleLongPressChanged(windowPoint: point) },
                    onEnded: { point in controller.handleLongPressEnded(windowPoint: point) },
                    onCancelled: { controller.handleLongPressCancelled() }
                )
            }
            .frame(height: 40)
            .contentShape(RoundedRectangle(cornerRadius: 20, style: .continuous))
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(FairyL10n.string("voice.hold_to_talk", locale: localeCode))
            .accessibilityHint(FairyL10n.string("voice.accessibility.hold_hint", locale: localeCode))
        }
    }

    private var voiceOverFallbackBar: some View {
        HStack(spacing: 8) {
            Button {
                controller.toggleVoiceOverDictation()
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: controller.isVoiceOverRecording ? "stop.circle.fill" : "mic.fill")
                        .font(.system(size: 15, weight: .semibold))
                    Text(
                        FairyL10n.string(
                            controller.isVoiceOverRecording ? "voice.finish_and_send" : "voice.start_dictation",
                            locale: localeCode
                        )
                    )
                        .font(.system(size: 15, weight: .semibold))
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                }
                .foregroundStyle(controller.isVoiceOverRecording ? MonochromeTokens.accentText : MonochromeTokens.inkPrimary)
                .frame(maxWidth: .infinity)
                .frame(height: 40)
                .background(
                    RoundedRectangle(cornerRadius: 20, style: .continuous)
                        .fill(controller.isVoiceOverRecording ? MonochromeTokens.accentPrimary : MonochromeTokens.surfaceSecondary)
                )
            }
            .buttonStyle(.plain)
            .accessibilityLabel(
                FairyL10n.string(
                    controller.isVoiceOverRecording ? "voice.finish_and_send" : "voice.start_dictation",
                    locale: localeCode
                )
            )

            if controller.isVoiceOverRecording {
                Button {
                    controller.cancelVoiceOverDictation()
                } label: {
                    Text(FairyL10n.string("voice.cancel", locale: localeCode))
                        .font(.system(size: 14, weight: .medium))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                        .padding(.horizontal, 12)
                        .frame(height: 40)
                        .background(
                            RoundedRectangle(cornerRadius: 20, style: .continuous)
                                .fill(MonochromeTokens.surfaceSecondary)
                        )
                }
                .buttonStyle(.plain)
                .accessibilityLabel(FairyL10n.string("voice.cancel_dictation", locale: localeCode))
            }
        }
        .frame(height: 40)
    }
}

/// Low-level `UILongPressGestureRecognizer` host preserving edge swipe-back and list scroll isolation.
private struct HoldToTalkGestureSurface: UIViewRepresentable {
    let onBegan: @MainActor () -> Void
    let onChanged: @MainActor (CGPoint) -> Void
    let onEnded: @MainActor (CGPoint) -> Void
    let onCancelled: @MainActor () -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(
            onBegan: onBegan,
            onChanged: onChanged,
            onEnded: onEnded,
            onCancelled: onCancelled
        )
    }

    func makeUIView(context: Context) -> UIView {
        let view = UIView(frame: .zero)
        view.backgroundColor = .clear
        view.isMultipleTouchEnabled = false

        let recognizer = UILongPressGestureRecognizer(
            target: context.coordinator,
            action: #selector(Coordinator.handleLongPress(_:))
        )
        recognizer.minimumPressDuration = HoldToTalkStateMachine.defaultMinimumPressDuration
        recognizer.allowableMovement = .greatestFiniteMagnitude
        recognizer.cancelsTouchesInView = false
        recognizer.delegate = context.coordinator
        view.addGestureRecognizer(recognizer)
        return view
    }

    func updateUIView(_ uiView: UIView, context: Context) {
        context.coordinator.onBegan = onBegan
        context.coordinator.onChanged = onChanged
        context.coordinator.onEnded = onEnded
        context.coordinator.onCancelled = onCancelled
    }

    @MainActor
    final class Coordinator: NSObject, UIGestureRecognizerDelegate {
        var onBegan: @MainActor () -> Void
        var onChanged: @MainActor (CGPoint) -> Void
        var onEnded: @MainActor (CGPoint) -> Void
        var onCancelled: @MainActor () -> Void

        init(
            onBegan: @escaping @MainActor () -> Void,
            onChanged: @escaping @MainActor (CGPoint) -> Void,
            onEnded: @escaping @MainActor (CGPoint) -> Void,
            onCancelled: @escaping @MainActor () -> Void
        ) {
            self.onBegan = onBegan
            self.onChanged = onChanged
            self.onEnded = onEnded
            self.onCancelled = onCancelled
        }

        @objc func handleLongPress(_ recognizer: UILongPressGestureRecognizer) {
            let windowPoint = recognizer.location(in: recognizer.view?.window)
            switch recognizer.state {
            case .began:
                onBegan()
            case .changed:
                onChanged(windowPoint)
            case .ended:
                onEnded(windowPoint)
            case .cancelled, .failed:
                onCancelled()
            default:
                break
            }
        }

        func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldReceive touch: UITouch) -> Bool {
            // Preserve the 28pt left-edge drawer pan zone (`P2-4`) and avoid stray edge touches.
            if let window = gestureRecognizer.view?.window {
                let pt = touch.location(in: window)
                if pt.x < HoldToTalkBarView.leftEdgeExclusionWidth {
                    return false
                }
            }
            return true
        }

        func gestureRecognizer(
            _ gestureRecognizer: UIGestureRecognizer,
            shouldRecognizeSimultaneouslyWith otherGestureRecognizer: UIGestureRecognizer
        ) -> Bool {
            // Do not compete with vertical scroll gestures once the hold-to-talk press is active.
            false
        }
    }
}
