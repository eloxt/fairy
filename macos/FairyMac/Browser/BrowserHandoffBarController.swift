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
    public let embedsSurface: Bool
    public let onTakeOver: () -> Void
    public let onResume: () -> Void
    public let onCancel: () -> Void

    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    public init(
        mode: BrowserHandoffBarMode,
        l10n: LanguageCoordinator,
        embedsSurface: Bool = true,
        onTakeOver: @escaping () -> Void = {},
        onResume: @escaping () -> Void = {},
        onCancel: @escaping () -> Void = {}
    ) {
        self.mode = mode
        self.l10n = l10n
        self.embedsSurface = embedsSurface
        self.onTakeOver = onTakeOver
        self.onResume = onResume
        self.onCancel = onCancel
    }

    public var body: some View {
        pillContent
            .padding(.horizontal, 12)
            .frame(height: BrowserHandoffBarController.pillHeight)
            .modifier(
                BrowserHandoffBarSurfaceModifier(
                    embedsSurface: embedsSurface,
                    reduceTransparency: reduceTransparency
                )
            )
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
    let embedsSurface: Bool
    let reduceTransparency: Bool

    @ViewBuilder
    func body(content: Content) -> some View {
        if !embedsSurface {
            content
        } else if #available(macOS 26.0, *), !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            content
                .glassEffect(.regular, in: Capsule())
        } else {
            content
                .background(FairyTheme.surfaceElevated, in: Capsule())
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
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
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
            .scaleEffect(isPressed && !shouldReduceMotion ? 0.96 : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.10), value: isHovered)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.08), value: isPressed)
            .onHover { isHovered = $0 }
    }
}

/// Exact `500x28pt` capsule surface container hosted directly as the `NSPanel.contentView` so
/// WindowServer renders native exterior shadows (`panel.hasShadow = true`) with zero transparent
/// padding intercepting clicks or overlapping the menu bar.
@MainActor
private final class BrowserHandoffPanelSurfaceView: NSView {
    private static let cornerRadius: CGFloat = BrowserHandoffBarController.pillHeight * 0.5

    private let visualEffectView = NSVisualEffectView()
    private let solidFallbackView = NSView()
    private var glassEffectView: NSView?
    private let hostedView: NSView
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    init(frame frameRect: NSRect, hostedView: NSView) {
        self.hostedView = hostedView
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.cornerRadius = Self.cornerRadius
        layer?.cornerCurve = .continuous
        layer?.masksToBounds = true

        visualEffectView.material = .hudWindow
        visualEffectView.blendingMode = .behindWindow
        visualEffectView.state = .active
        visualEffectView.frame = bounds
        visualEffectView.autoresizingMask = [.width, .height]
        addSubview(visualEffectView)

        solidFallbackView.wantsLayer = true
        solidFallbackView.frame = bounds
        solidFallbackView.autoresizingMask = [.width, .height]
        addSubview(solidFallbackView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView(frame: bounds)
            glass.cornerRadius = Self.cornerRadius
            glass.style = .regular
            glass.autoresizingMask = [.width, .height]
            addSubview(glass)
            self.glassEffectView = glass
        }

        hostedView.frame = bounds
        hostedView.autoresizingMask = [.width, .height]
        addSubview(hostedView)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applySurface()
            }
        }

        applySurface()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    override func layout() {
        super.layout()
        visualEffectView.frame = bounds
        solidFallbackView.frame = bounds
        glassEffectView?.frame = bounds
        if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView, !glass.isHidden {
            hostedView.frame = glass.bounds
        } else {
            hostedView.frame = bounds
        }
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applySurface()
    }

    func applySurface() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            solidFallbackView.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                visualEffectView.isHidden = true
                visualEffectView.state = .inactive
                solidFallbackView.isHidden = true
                glass.isHidden = false
                glass.cornerRadius = Self.cornerRadius
                glass.tintColor = nil
                if glass.contentView !== hostedView {
                    hostedView.removeFromSuperview()
                    hostedView.frame = glass.bounds
                    glass.contentView = hostedView
                }
                layer?.borderWidth = 0
                layer?.borderColor = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === hostedView {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                visualEffectView.isHidden = reduceTrans
                visualEffectView.state = reduceTrans ? .inactive : .active
                solidFallbackView.isHidden = !reduceTrans
                if hostedView.superview !== self {
                    hostedView.frame = bounds
                    addSubview(hostedView)
                }
                layer?.borderWidth = FairyTheme.hairlineWidth
                layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
            }
        }
    }
}

/// Manages the lightweight 28pt floating takeover bar (`NSPanel`) positioned at the top center
/// of the active screen without stealing focus from the browser window.
@MainActor
public final class BrowserHandoffBarController {
    public static let pillWidth: CGFloat = 500
    public static let pillHeight: CGFloat = 28

    private let l10n: LanguageCoordinator
    private var panel: NSPanel?
    private var hostingView: NSHostingView<BrowserHandoffBarView>?
    private var surfaceView: BrowserHandoffPanelSurfaceView?
    private var currentMode: BrowserHandoffBarMode?
    private nonisolated(unsafe) var screenParametersObserver: NSObjectProtocol?

    internal var panelForTesting: NSPanel? { panel }
    internal var screenVisibleFrameOverrideForTesting: NSRect?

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
        let barView = makeView(for: mode)
        installScreenParametersObserverIfNeeded()

        if let existingPanel = panel, let existingHost = hostingView {
            existingHost.rootView = barView
            surfaceView?.applySurface()
            repositionPanel(existingPanel)
            if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil {
                existingPanel.orderBack(nil)
            } else {
                existingPanel.orderFront(nil)
            }
            return
        }

        let panelSize = NSSize(width: Self.pillWidth, height: Self.pillHeight)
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
        newPanel.hasShadow = true
        newPanel.hidesOnDeactivate = false
        newPanel.becomesKeyOnlyIfNeeded = true
        newPanel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]

        let host = NSHostingView(rootView: barView)
        host.safeAreaRegions = []
        host.frame = NSRect(origin: .zero, size: panelSize)
        let surface = BrowserHandoffPanelSurfaceView(frame: NSRect(origin: .zero, size: panelSize), hostedView: host)
        newPanel.contentView = surface

        repositionPanel(newPanel)

        self.panel = newPanel
        self.hostingView = host
        self.surfaceView = surface
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil {
            newPanel.orderBack(nil)
        } else {
            newPanel.orderFront(nil)
        }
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
        surfaceView = nil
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
        let visible: NSRect
        if let override = screenVisibleFrameOverrideForTesting {
            visible = override
        } else if let screen = NSApp.keyWindow?.screen ?? NSScreen.main ?? NSScreen.screens.first {
            visible = screen.visibleFrame
        } else {
            return
        }
        let barSize = targetPanel.frame.size
        let x = floor(visible.midX - (barSize.width / 2.0))
        // Place the exact 500x28pt pill 10pt below visible.maxY and guarantee maxY <= visible.maxY.
        let y = floor(min(visible.maxY - barSize.height, visible.maxY - Self.pillHeight - 10.0))
        targetPanel.setFrameOrigin(NSPoint(x: x, y: y))
    }

    private func makeView(for mode: BrowserHandoffBarMode) -> BrowserHandoffBarView {
        BrowserHandoffBarView(
            mode: mode,
            l10n: l10n,
            embedsSurface: false,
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
