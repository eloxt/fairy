import SwiftUI
import UIKit

/// Freezes displayed list ordering while the user's finger is touching or a scroll view is decelerating,
/// preventing background sync updates from shifting rows underneath a tap (`v3-0-arch-design.md` §7).
@MainActor
public final class ListHold<Item: Identifiable & Equatable>: ObservableObject {
    @Published public private(set) var displayed: [Item]
    public private(set) var isHeld: Bool = false

    private var latest: [Item]
    private var hasPendingOrderUpdate: Bool = false

    public init(_ initial: [Item] = []) {
        self.displayed = initial
        self.latest = initial
    }

    /// Feeds the latest authoritative list from the session controller.
    /// - If NOT held: updates `displayed` immediately.
    /// - If held: updates in-place fields for already-displayed IDs (e.g., unread badge or preview),
    ///   while deferring row insertions/removals/reordering until `setHeld(false)`.
    public func sync(_ incoming: [Item]) {
        latest = incoming
        guard isHeld else {
            displayed = incoming
            hasPendingOrderUpdate = false
            return
        }

        let incomingByID = Dictionary(uniqueKeysWithValues: incoming.map { ($0.id, $0) })
        let updatedInPlace = displayed.map { item in
            incomingByID[item.id] ?? item
        }
        if updatedInPlace != displayed {
            displayed = updatedInPlace
        }
        if incoming.map(\.id) != displayed.map(\.id) {
            hasPendingOrderUpdate = true
        }
    }

    public func setHeld(_ held: Bool) {
        guard held != isHeld else { return }
        isHeld = held
        if !held && hasPendingOrderUpdate {
            displayed = latest
            hasPendingOrderUpdate = false
        }
    }
}

/// Passive touch/scroll observer attached to the nearest enclosing `UIScrollView`.
/// Strictly enforces INV-9: `.allowsHitTesting(false)` in SwiftUI and `isUserInteractionEnabled = false` in UIKit.
public struct HandWatchOverlay: View {
    public let onHoldChanged: (Bool) -> Void

    public init(onHoldChanged: @escaping (Bool) -> Void) {
        self.onHoldChanged = onHoldChanged
    }

    public var body: some View {
        HandWatchRepresentable(onHoldChanged: onHoldChanged)
            .allowsHitTesting(false)
    }
}

private struct HandWatchRepresentable: UIViewRepresentable {
    let onHoldChanged: (Bool) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(onHoldChanged: onHoldChanged)
    }

    func makeUIView(context: Context) -> HandWatchAnchorView {
        let view = HandWatchAnchorView()
        view.backgroundColor = .clear
        view.isUserInteractionEnabled = false
        view.onAttachScrollView = { [weak coordinator = context.coordinator] scrollView in
            coordinator?.attach(to: scrollView)
        }
        return view
    }

    func updateUIView(_ uiView: HandWatchAnchorView, context: Context) {
        context.coordinator.onHoldChanged = onHoldChanged
    }

    static func dismantleUIView(_ uiView: HandWatchAnchorView, coordinator: Coordinator) {
        coordinator.detach()
    }

    @MainActor
    final class Coordinator: NSObject {
        var onHoldChanged: (Bool) -> Void
        private weak var observedScrollView: UIScrollView?
        private var isCurrentlyHeld = false

        init(onHoldChanged: @escaping (Bool) -> Void) {
            self.onHoldChanged = onHoldChanged
        }

        func attach(to scrollView: UIScrollView) {
            guard observedScrollView !== scrollView else { return }
            detach()
            observedScrollView = scrollView
            scrollView.panGestureRecognizer.addTarget(self, action: #selector(handlePan(_:)))
        }

        func detach() {
            observedScrollView?.panGestureRecognizer.removeTarget(self, action: #selector(handlePan(_:)))
            observedScrollView = nil
            updateHeld(false)
        }

        @objc private func handlePan(_ recognizer: UIPanGestureRecognizer) {
            let active = recognizer.state == .began || recognizer.state == .changed
            updateHeld(active)
        }

        private func updateHeld(_ held: Bool) {
            guard held != isCurrentlyHeld else { return }
            isCurrentlyHeld = held
            onHoldChanged(held)
        }
    }
}

private final class HandWatchAnchorView: UIView {
    var onAttachScrollView: ((UIScrollView) -> Void)?

    override func didMoveToSuperview() {
        super.didMoveToSuperview()
        locateScrollView()
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        locateScrollView()
    }

    private func locateScrollView() {
        var cursor: UIView? = superview
        while let current = cursor {
            if let sv = current as? UIScrollView {
                onAttachScrollView?(sv)
                return
            }
            cursor = current.superview
        }
    }
}
