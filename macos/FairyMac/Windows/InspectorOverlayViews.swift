import AppKit
import Foundation

/// Translucent scrim placed behind the `300pt` right-edge Inspector overlay drawer.
/// Shared by `MainSplitViewController` and `PopoutBotWindowController`; updates live
/// on Light/Dark appearance switches and dismisses the drawer on click-outside.
@MainActor
final class InspectorOverlayScrimView: NSView {
    var onDismissTapped: (() -> Void)?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        applyAppearance()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyAppearance()
    }

    override func mouseDown(with event: NSEvent) {
        onDismissTapped?()
    }

    override func isAccessibilityElement() -> Bool {
        true
    }

    override func accessibilityRole() -> NSAccessibility.Role? {
        .button
    }

    override func accessibilityPerformPress() -> Bool {
        onDismissTapped?()
        return true
    }

    func setDismissAccessibilityLabel(_ label: String) {
        setAccessibilityLabel(label)
    }

    private func applyAppearance() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
            layer?.backgroundColor = NSColor.black.withAlphaComponent(isDark ? 0.26 : 0.10).cgColor
        }
    }
}

/// Elevated `300pt` right-edge overlay drawer container hosting `InspectorShellViewController.view`
/// when a window is too narrow or screen-constrained to expand inline.
/// Shared by `MainSplitViewController` and `PopoutBotWindowController`.
@MainActor
final class InspectorOverlayDrawerContainerView: NSView {
    private let leftHairline = NSView()
    private weak var hostedView: NSView?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.masksToBounds = false

        leftHairline.wantsLayer = true
        addSubview(leftHairline)
        applyChrome()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override var acceptsFirstResponder: Bool { true }

    override func layout() {
        super.layout()
        layoutHostedView()
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyChrome()
    }

    func hostInspectorView(_ view: NSView) {
        if let existing = hostedView, existing !== view {
            existing.removeFromSuperview()
        }
        hostedView = view
        view.translatesAutoresizingMaskIntoConstraints = true
        view.autoresizingMask = [.width, .height]
        if view.superview !== self {
            addSubview(view, positioned: .below, relativeTo: leftHairline)
        }
        layoutHostedView()
    }

    func clearHostedView(_ view: NSView) {
        if hostedView === view {
            hostedView = nil
        }
        if view.superview === self {
            view.removeFromSuperview()
        }
    }

    func layoutHostedView() {
        let hairlineW = FairyTheme.hairlineWidth
        leftHairline.frame = NSRect(x: 0, y: 0, width: hairlineW, height: bounds.height)
        guard let hostedView, hostedView.superview === self else {
            self.hostedView = nil
            return
        }
        hostedView.frame = NSRect(
            x: hairlineW,
            y: 0,
            width: max(0, bounds.width - hairlineW),
            height: bounds.height
        )
    }

    private func applyChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
            layer?.backgroundColor = FairyTheme.surfaceInspectorNS.cgColor
            leftHairline.layer?.backgroundColor = FairyTheme.hairlineDefaultNS.cgColor
            let shadow = NSShadow()
            shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.42 : 0.18)
            shadow.shadowBlurRadius = 16
            shadow.shadowOffset = NSSize(width: -4, height: 0)
            self.shadow = shadow
        }
    }
}

/// Lightweight stable placeholder view controller owned permanently by `MainSplitViewController.inspectorItem`.
/// Guarantees that `NSSplitViewItem.viewController.view` is NEVER removed from `NSSplitView` while the
/// actual `InspectorShellViewController` safely moves between this inline slot and the overlay drawer.
@MainActor
final class InspectorInlineSlotViewController: NSViewController {
    private weak var hostedChildController: NSViewController?

    override func loadView() {
        let slot = NSView(frame: NSRect(x: 0, y: 0, width: MainSplitLayoutModel.inspectorDefaultWidth, height: 760))
        slot.autoresizingMask = [.width, .height]
        self.view = slot
    }

    override func viewDidLayout() {
        super.viewDidLayout()
        hostedChildController?.view.frame = view.bounds
    }

    func attach(_ childController: NSViewController) {
        _ = self.view
        _ = childController.view
        if childController.parent !== self {
            childController.view.removeFromSuperview()
            childController.removeFromParent()
            addChild(childController)
        }
        if childController.view.superview !== view {
            childController.view.translatesAutoresizingMaskIntoConstraints = true
            childController.view.autoresizingMask = [.width, .height]
            childController.view.frame = view.bounds
            view.addSubview(childController.view)
        } else {
            childController.view.frame = view.bounds
        }
        hostedChildController = childController
    }

    func detach(_ childController: NSViewController) {
        if hostedChildController === childController {
            hostedChildController = nil
        }
        if childController.view.superview === view {
            childController.view.removeFromSuperview()
        }
        if childController.parent === self {
            childController.removeFromParent()
        }
    }
}
