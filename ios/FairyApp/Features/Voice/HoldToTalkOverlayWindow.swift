import FairyCore
import SwiftUI
import UIKit

/// Manages an independent top-level `UIWindow` (`host.windowLevel + 1`, non-interactive passthrough)
/// for the Hold-to-Talk recording overlay so active `UILongPressGestureRecognizer` touches in the
/// underlying chat window are never cancelled or intercepted (`fairy-ios-ui-spec-v1-0.md` §三.3).
@MainActor
public final class HoldToTalkOverlayWindowManager {
    private var overlayWindow: UIWindow?
    private var hostingController: UIHostingController<HoldToTalkOverlayView>?

    public init() {}

    public func update(isPresented: Bool, hostWindow: UIWindow?, controller: HoldToTalkController) {
        if isPresented {
            present(hostWindow: hostWindow, controller: controller)
        } else {
            dismiss()
        }
    }

    private func present(hostWindow: UIWindow?, controller: HoldToTalkController) {
        guard let windowScene = hostWindow?.windowScene
            ?? UIApplication.shared.connectedScenes
                .compactMap({ $0 as? UIWindowScene })
                .first(where: { $0.activationState == .foregroundActive })
            ?? UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first else {
            return
        }

        let resolvedStyle = Self.resolveOverrideStyle(hostWindow: hostWindow, in: windowScene)

        if let existing = overlayWindow {
            existing.overrideUserInterfaceStyle = resolvedStyle
            existing.isHidden = false
            return
        }

        let window = UIWindow(windowScene: windowScene)
        let baseLevel = hostWindow?.windowLevel ?? .normal
        window.windowLevel = UIWindow.Level(rawValue: baseLevel.rawValue + 1)
        window.backgroundColor = .clear
        window.isUserInteractionEnabled = false
        window.overrideUserInterfaceStyle = resolvedStyle

        let host = UIHostingController(rootView: HoldToTalkOverlayView(controller: controller))
        host.view.backgroundColor = .clear
        window.rootViewController = host
        window.isHidden = false

        self.overlayWindow = window
        self.hostingController = host
    }

    public static func resolveOverrideStyle(
        hostWindow: UIWindow?,
        in windowScene: UIWindowScene?
    ) -> UIUserInterfaceStyle {
        if let hostWindow, hostWindow.overrideUserInterfaceStyle != .unspecified {
            return hostWindow.overrideUserInterfaceStyle
        }
        if let keyWindow = windowScene?.windows.first(where: \.isKeyWindow),
           keyWindow.overrideUserInterfaceStyle != .unspecified {
            return keyWindow.overrideUserInterfaceStyle
        }
        return WindowAppearanceController.currentStyle
    }

    public func dismiss() {
        overlayWindow?.isHidden = true
        overlayWindow?.rootViewController = nil
        overlayWindow = nil
        hostingController = nil
    }
}

/// Invisible UIViewRepresentable anchor that binds `HoldToTalkOverlayWindowManager` to the host `UIWindow`.
public struct HoldToTalkOverlayWindowHost: UIViewRepresentable {
    @ObservedObject public var controller: HoldToTalkController

    public init(controller: HoldToTalkController) {
        self.controller = controller
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator()
    }

    public func makeUIView(context: Context) -> UIView {
        let view = UIView(frame: .zero)
        view.isUserInteractionEnabled = false
        view.backgroundColor = .clear
        return view
    }

    public func updateUIView(_ uiView: UIView, context: Context) {
        context.coordinator.manager.update(
            isPresented: controller.isOverlayPresented,
            hostWindow: uiView.window,
            controller: controller
        )
    }

    public static func dismantleUIView(_ uiView: UIView, coordinator: Coordinator) {
        coordinator.manager.dismiss()
    }

    @MainActor
    public final class Coordinator {
        let manager = HoldToTalkOverlayWindowManager()
    }
}

// MARK: - Recording Overlay SwiftUI View

/// Full-screen Hold-to-Talk overlay following `fairy-ios-ui-spec-v1-0.md` §三.3 & V3.2 I-2:
/// - `black@0.50` translucent backdrop (strictly NO Gaussian blur so chat context stays legible)
/// - Real-time transcript bubble (`Radius 16`, Light `#FFFFFF` / Dark `#3A3A3C`)
/// - Dual `64×64pt` circular gesture targets (`xmark` Cancel red / `character.cursor.ibeam` Edit Text monochrome)
///   locked inside fixed-width `112pt` columns (I-2) so `isArmed` label flips cause **0pt horizontal drift**
/// - Bottom `Ellipse` dome (Light `white@0.94` / Dark `#48484A`) with 4-bar monochrome `VoiceLevelMeterView`
public struct HoldToTalkOverlayView: View {
    /// Fixed column width (`112pt`) for both circular target stacks preventing English/Chinese
    /// label length changes from shifting `cancelRect` / `editTextRect` while dragging (V3.2 I-2).
    public static let targetColumnWidth: CGFloat = 112

    @ObservedObject public var controller: HoldToTalkController
    @Environment(\.colorScheme) private var colorScheme
    @State private var targetsVisible = false

    public init(controller: HoldToTalkController) {
        self.controller = controller
    }

    public static func cancelLabel(isArmed: Bool, locale: String? = nil) -> String {
        FairyL10n.string(isArmed ? "voice.release_to_cancel_short" : "voice.cancel", locale: locale)
    }

    public static func editTextLabel(isArmed: Bool, locale: String? = nil) -> String {
        FairyL10n.string(isArmed ? "voice.edit_text" : "voice.to_text", locale: locale)
    }

    public static func bottomHint(for zone: VoiceHitZone, locale: String? = nil) -> String {
        switch zone {
        case .send:
            return FairyL10n.string("voice.release_to_send", locale: locale)
        case .cancel:
            return FairyL10n.string("voice.release_to_cancel", locale: locale)
        case .editText:
            return FairyL10n.string("voice.release_to_edit", locale: locale)
        }
    }

    private var domeFillColor: Color {
        colorScheme == .dark
            ? Color(red: 72.0 / 255.0, green: 72.0 / 255.0, blue: 74.0 / 255.0)
            : Color.white.opacity(0.94)
    }

    private var transcriptCardFill: Color {
        colorScheme == .dark
            ? Color(red: 58.0 / 255.0, green: 58.0 / 255.0, blue: 60.0 / 255.0)
            : Color.white
    }

    private var bottomHintText: String {
        Self.bottomHint(for: controller.activeZone)
    }

    public var body: some View {
        ZStack(alignment: .bottom) {
            // Pure dim mask — NO blur per spec §三.3
            Color.black.opacity(0.50)
                .ignoresSafeArea()

            VStack(spacing: 0) {
                Spacer(minLength: 80)

                // Live transcript preview bubble
                if !controller.partialTranscript.isEmpty {
                    Text(controller.partialTranscript)
                        .font(.system(size: 16, weight: .regular))
                        .foregroundStyle(colorScheme == .dark ? Color.white : Color.black)
                        .lineLimit(5)
                        .multilineTextAlignment(.leading)
                        .frame(maxWidth: 300, alignment: .leading)
                        .padding(.horizontal, 16)
                        .padding(.vertical, 12)
                        .background(
                            RoundedRectangle(cornerRadius: 16, style: .continuous)
                                .fill(transcriptCardFill)
                        )
                        .shadow(color: Color.black.opacity(0.18), radius: 12, x: 0, y: 4)
                        .padding(.horizontal, 24)
                        .padding(.bottom, 32)
                        .transition(.opacity.combined(with: .move(edge: .bottom)))
                }

                // Dual 64×64pt circular targets
                HStack {
                    cancelTargetButton
                        .opacity(targetsVisible ? 1 : 0)
                        .offset(y: targetsVisible ? 0 : 18)
                        .animation(.easeOut(duration: 0.28), value: targetsVisible)

                    Spacer()

                    editTextTargetButton
                        .opacity(targetsVisible ? 1 : 0)
                        .offset(y: targetsVisible ? 0 : 18)
                        .animation(.easeOut(duration: 0.28).delay(0.04), value: targetsVisible)
                }
                .padding(.horizontal, 44)
                .padding(.bottom, 26)

                // Bottom speaking dome (`Ellipse`) + 4-bar equalizer
                speakingDome
            }
        }
        .ignoresSafeArea(edges: .bottom)
        .onAppear {
            targetsVisible = true
        }
        .onDisappear {
            targetsVisible = false
        }
    }

    private var cancelTargetButton: some View {
        let isArmed = controller.activeZone == .cancel
        return VStack(spacing: 8) {
            ZStack {
                Circle()
                    .fill(isArmed ? MonochromeTokens.semanticDanger : Color(white: 0.22).opacity(0.92))
                    .frame(width: 64, height: 64)
                Image(systemName: "xmark")
                    .font(.system(size: 22, weight: .semibold))
                    .foregroundStyle(isArmed ? Color.white : Color.white.opacity(0.85))
            }
            .scaleEffect(isArmed ? 1.12 : 1.0)
            .animation(.spring(response: 0.22, dampingFraction: 0.72), value: isArmed)
            .background(
                GeometryReader { proxy in
                    Color.clear
                        .onAppear {
                            controller.targetRegistry.cancelRect = proxy.frame(in: .global)
                        }
                        .onChange(of: proxy.frame(in: .global)) { _, newFrame in
                            controller.targetRegistry.cancelRect = newFrame
                        }
                }
            )

            Text(Self.cancelLabel(isArmed: isArmed))
                .font(.system(size: 12, weight: isArmed ? .semibold : .regular))
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .foregroundStyle(isArmed ? Color.white : Color.white.opacity(0.75))
        }
        .frame(width: Self.targetColumnWidth)
    }

    private var editTextTargetButton: some View {
        let isArmed = controller.activeZone == .editText
        let armedFill = colorScheme == .dark ? Color.white : Color.black
        let armedIcon = colorScheme == .dark ? Color.black : Color.white

        return VStack(spacing: 8) {
            ZStack {
                Circle()
                    .fill(isArmed ? armedFill : Color(white: 0.22).opacity(0.92))
                    .frame(width: 64, height: 64)
                Image(systemName: "character.cursor.ibeam")
                    .font(.system(size: 21, weight: .semibold))
                    .foregroundStyle(isArmed ? armedIcon : Color.white.opacity(0.85))
            }
            .scaleEffect(isArmed ? 1.12 : 1.0)
            .animation(.spring(response: 0.22, dampingFraction: 0.72), value: isArmed)
            .background(
                GeometryReader { proxy in
                    Color.clear
                        .onAppear {
                            controller.targetRegistry.editTextRect = proxy.frame(in: .global)
                        }
                        .onChange(of: proxy.frame(in: .global)) { _, newFrame in
                            controller.targetRegistry.editTextRect = newFrame
                        }
                }
            )

            Text(Self.editTextLabel(isArmed: isArmed))
                .font(.system(size: 12, weight: isArmed ? .semibold : .regular))
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .foregroundStyle(isArmed ? Color.white : Color.white.opacity(0.75))
        }
        .frame(width: Self.targetColumnWidth)
    }

    private var speakingDome: some View {
        ZStack(alignment: .top) {
            GeometryReader { geo in
                Ellipse()
                    .fill(domeFillColor)
                    .frame(width: geo.size.width * 1.48, height: 220)
                    .position(x: geo.size.width / 2, y: 118)
            }
            .frame(height: 126)

            VStack(spacing: 12) {
                Text(bottomHintText)
                    .font(.system(size: 13, weight: .medium))
                    .foregroundStyle(
                        controller.activeZone == .cancel
                            ? MonochromeTokens.semanticDanger
                            : (colorScheme == .dark ? Color.white.opacity(0.82) : Color.black.opacity(0.68))
                    )

                VoiceLevelMeterView(
                    ratios: controller.barRatios,
                    tint: colorScheme == .dark ? Color.white : Color.black
                )
            }
            .padding(.top, 26)
        }
        .frame(height: 126)
        .clipped()
    }
}

/// 4-bar monochrome equalizer (`3pt` width, `3pt` spacing, weights `[0.55, 1.0, 0.8, 0.4]`).
public struct VoiceLevelMeterView: View {
    public let ratios: [Double]
    public let tint: Color
    public var maxHeight: CGFloat = 24

    public init(ratios: [Double], tint: Color, maxHeight: CGFloat = 24) {
        self.ratios = ratios
        self.tint = tint
        self.maxHeight = maxHeight
    }

    public var body: some View {
        HStack(spacing: 3) {
            ForEach(0..<4, id: \.self) { index in
                let ratio = index < ratios.count ? ratios[index] : 0.15
                Capsule(style: .continuous)
                    .fill(tint)
                    .frame(width: 3, height: max(4, maxHeight * CGFloat(ratio)))
                    .animation(.linear(duration: 0.06), value: ratio)
            }
        }
        .frame(height: maxHeight)
    }
}
