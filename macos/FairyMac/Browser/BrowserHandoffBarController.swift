import AppKit
import FairyCore
import SwiftUI

// MARK: - Floating 28pt Takeover Bar State

public enum BrowserHandoffBarMode: Sendable, Equatable {
    case controlling(siteHost: String?)
    case waitingHuman(handoffID: String, kind: BrowserHandoffKind, siteHost: String?)
}

// MARK: - SwiftUI 28pt Floating Bar View

/// Lightweight 28pt Monochrome pill bar floating over the managed browser session.
/// Zero system blue; adheres strictly to HIG V2.2 Monochrome tokens + macOS 26+ Liquid Glass.
public struct BrowserHandoffBarView: View {
    public let mode: BrowserHandoffBarMode
    public let l10n: LanguageCoordinator
    public let onTakeOver: () -> Void
    public let onResume: () -> Void
    public let onCancel: () -> Void

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    public init(
        mode: BrowserHandoffBarMode,
        l10n: LanguageCoordinator,
        onTakeOver: @escaping () -> Void = {},
        onResume: @escaping () -> Void = {},
        onCancel: @escaping () -> Void = {}
    ) {
        self.mode = mode
        self.l10n = l10n
        self.onTakeOver = onTakeOver
        self.onResume = onResume
        self.onCancel = onCancel
    }

    public var body: some View {
        pillContent
            .padding(.horizontal, 12)
            .frame(height: 28)
            .modifier(BrowserHandoffBarSurfaceModifier(isDark: colorScheme == .dark, reduceTransparency: reduceTransparency))
            .fairyNativeAccentGuard()
    }

    private var pillContent: some View {
        HStack(spacing: 10) {
            Circle()
                .fill(statusIndicatorColor)
                .frame(width: 7, height: 7)

            Text(statusText)
                .font(.system(size: 11.5, weight: .medium))
                .foregroundStyle(FairyTheme.inkPrimary)
                .lineLimit(1)
                .truncationMode(.tail)

            Spacer(minLength: 8)

            switch mode {
            case .controlling:
                Button(l10n.localized("browser.bar.take_over"), action: onTakeOver)
                    .buttonStyle(BrowserHandoffPillButtonStyle(variant: .secondary))

            case .waitingHuman:
                Button(l10n.localized("browser.bar.cancel"), action: onCancel)
                    .buttonStyle(BrowserHandoffPillButtonStyle(variant: .subtle))

                Button(l10n.localized("browser.bar.done_continue"), action: onResume)
                    .buttonStyle(BrowserHandoffPillButtonStyle(variant: .prominent))
            }
        }
    }

    private var statusIndicatorColor: Color {
        switch mode {
        case .controlling:
            return FairyTheme.semanticSuccess
        case .waitingHuman:
            return FairyTheme.semanticWarning
        }
    }

    private var statusText: String {
        switch mode {
        case .controlling(let host):
            if let host, !host.isEmpty {
                return "\(l10n.localized("browser.bar.controlling")) · \(host)"
            }
            return l10n.localized("browser.bar.controlling")
        case .waitingHuman(_, let kind, let host):
            let kindTitle = FairyToolLocalizer.browserHandoffKindLabel(for: kind, locale: l10n.resolvedBundleCode)
            let waiting = l10n.localized("browser.handoff.status.waiting")
            if let host, !host.isEmpty {
                return "\(waiting) · \(kindTitle) · \(host)"
            }
            return "\(waiting) · \(kindTitle)"
        }
    }
}

// MARK: - Non-Activating 28pt Floating NSPanel Controller

private struct BrowserHandoffBarSurfaceModifier: ViewModifier {
    let isDark: Bool
    let reduceTransparency: Bool

    func body(content: Content) -> some View {
        if #available(macOS 26.0, *), !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            content
                .glassEffect(.regular, in: Capsule())
        } else {
            content
                .background(
                    Capsule()
                        .fill(FairyTheme.surfaceElevated)
                        .shadow(color: Color.black.opacity(isDark ? 0.36 : 0.12), radius: 8, y: 2)
                )
                .overlay(
                    Capsule()
                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                )
        }
    }
}

private struct BrowserHandoffPillButtonStyle: ButtonStyle {
    enum Variant {
        case prominent
        case secondary
        case subtle
    }

    let variant: Variant

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    func makeBody(configuration: Configuration) -> some View {
        let isPressed = configuration.isPressed
        let fg: Color = {
            switch variant {
            case .prominent:
                return FairyTheme.accentText
            case .secondary:
                return FairyTheme.inkPrimary
            case .subtle:
                return (isHovered || isPressed) ? FairyTheme.inkPrimary : FairyTheme.inkSecondary
            }
        }()
        let bg: Color = {
            switch variant {
            case .prominent:
                return isPressed
                    ? FairyTheme.accentPrimary.opacity(0.78)
                    : (isHovered ? FairyTheme.accentPrimary.opacity(0.88) : FairyTheme.accentPrimary)
            case .secondary:
                return isPressed
                    ? FairyTheme.inkFillPressed
                    : (isHovered ? FairyTheme.inkFillSelected : FairyTheme.inkFillHover)
            case .subtle:
                return isPressed
                    ? FairyTheme.inkFillPressed
                    : (isHovered ? FairyTheme.inkFillHover : Color.clear)
            }
        }()

        return configuration.label
            .font(.system(size: 11, weight: variant == .subtle ? .medium : .semibold))
            .foregroundStyle(fg)
            .padding(.horizontal, variant == .subtle ? 8 : 10)
            .frame(height: 20)
            .background(bg, in: Capsule())
            .contentShape(Capsule())
            .scaleEffect(isPressed && !reduceMotion ? 0.96 : 1.0)
            .animation(reduceMotion ? nil : .easeOut(duration: 0.10), value: isHovered)
            .animation(reduceMotion ? nil : .easeOut(duration: 0.08), value: isPressed)
            .onHover { isHovered = $0 }
    }
}

private struct BrowserHandoffPanelContainerView: View {
    let barView: BrowserHandoffBarView

    var body: some View {
        barView
            .frame(width: BrowserHandoffBarController.pillWidth, height: BrowserHandoffBarController.pillHeight)
            .padding(.horizontal, BrowserHandoffBarController.shadowPaddingH)
            .padding(.vertical, BrowserHandoffBarController.shadowPaddingV)
    }
}

/// Manages the lightweight 28pt floating takeover bar (`NSPanel`) positioned at the top center
/// of the active screen without stealing focus from the browser window.
@MainActor
public final class BrowserHandoffBarController {
    static let pillWidth: CGFloat = 500
    static let pillHeight: CGFloat = 28
    static let shadowPaddingH: CGFloat = 14
    static let shadowPaddingV: CGFloat = 12

    private let l10n: LanguageCoordinator
    private var panel: NSPanel?
    private var hostingView: NSHostingView<BrowserHandoffPanelContainerView>?
    private var currentMode: BrowserHandoffBarMode?
    private nonisolated(unsafe) var screenParametersObserver: NSObjectProtocol?

    public var onTakeOver: (() -> Void)?
    public var onResume: ((String) -> Void)?
    public var onCancel: ((String) -> Void)?

    public init(l10n: LanguageCoordinator = LanguageCoordinator()) {
        self.l10n = l10n
    }

    deinit {
        if let observer = screenParametersObserver {
            NotificationCenter.default.removeObserver(observer)
        }
    }

    public var isVisible: Bool {
        panel?.isVisible ?? false
    }

    public func show(mode: BrowserHandoffBarMode) {
        currentMode = mode
        let wrapped = BrowserHandoffPanelContainerView(barView: makeView(for: mode))
        installScreenParametersObserverIfNeeded()

        if let existingPanel = panel, let existingHost = hostingView {
            existingHost.rootView = wrapped
            repositionPanel(existingPanel)
            existingPanel.orderFront(nil)
            return
        }

        let panelSize = NSSize(
            width: Self.pillWidth + Self.shadowPaddingH * 2,
            height: Self.pillHeight + Self.shadowPaddingV * 2
        )
        let newPanel = NSPanel(
            contentRect: NSRect(origin: .zero, size: panelSize),
            styleMask: [.nonactivatingPanel, .borderless],
            backing: .buffered,
            defer: false
        )
        newPanel.isFloatingPanel = true
        newPanel.level = .floating
        newPanel.backgroundColor = .clear
        newPanel.isOpaque = false
        newPanel.hasShadow = false
        newPanel.hidesOnDeactivate = false
        newPanel.becomesKeyOnlyIfNeeded = true
        newPanel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]

        let host = NSHostingView(rootView: wrapped)
        host.frame = NSRect(origin: .zero, size: panelSize)
        newPanel.contentView = host

        repositionPanel(newPanel)

        self.panel = newPanel
        self.hostingView = host
        newPanel.orderFront(nil)
    }

    public func hide() {
        currentMode = nil
        if let observer = screenParametersObserver {
            NotificationCenter.default.removeObserver(observer)
            screenParametersObserver = nil
        }
        panel?.orderOut(nil)
        panel = nil
        hostingView = nil
    }

    private func installScreenParametersObserverIfNeeded() {
        guard screenParametersObserver == nil else { return }
        screenParametersObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didChangeScreenParametersNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self, let panel = self.panel else { return }
                self.repositionPanel(panel)
            }
        }
    }

    private func repositionPanel(_ targetPanel: NSPanel) {
        guard let screen = NSApp.keyWindow?.screen ?? NSScreen.main ?? NSScreen.screens.first else {
            return
        }
        let visible = screen.visibleFrame
        let barSize = targetPanel.frame.size
        let x = visible.midX - (barSize.width / 2.0)
        // Offset by shadowPaddingV so the visible 28pt pill sits 10pt below visible.maxY with full unclipped shadow.
        let y = visible.maxY - Self.pillHeight - 10.0 - Self.shadowPaddingV
        targetPanel.setFrameOrigin(NSPoint(x: x, y: y))
    }

    private func makeView(for mode: BrowserHandoffBarMode) -> BrowserHandoffBarView {
        BrowserHandoffBarView(
            mode: mode,
            l10n: l10n,
            onTakeOver: { [weak self] in
                self?.onTakeOver?()
            },
            onResume: { [weak self] in
                if case .waitingHuman(let handoffID, _, _) = mode {
                    self?.onResume?(handoffID)
                }
            },
            onCancel: { [weak self] in
                if case .waitingHuman(let handoffID, _, _) = mode {
                    self?.onCancel?(handoffID)
                }
            }
        )
    }
}
