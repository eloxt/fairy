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

/// Passive touch/scroll observer attached to the SwiftUI `List`'s underlying `UIScrollView`
/// (locating it across ancestors, siblings, and descendants — P1-7).
/// Holds list order throughout both active dragging and deceleration (`isDragging || isDecelerating`),
/// with zero timers/polling at rest.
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

internal struct HandWatchRepresentable: UIViewRepresentable {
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
        uiView.locateScrollViewIfNeeded()
    }

    static func dismantleUIView(_ uiView: HandWatchAnchorView, coordinator: Coordinator) {
        coordinator.detach()
    }

    @MainActor
    final class Coordinator: NSObject {
        var onHoldChanged: (Bool) -> Void
        private weak var observedScrollView: UIScrollView?
        private var contentOffsetObservation: NSKeyValueObservation?
        private var settleTask: Task<Void, Never>?
        private var isCurrentlyHeld = false
        private var lastScrollOffsetTimestamp: CFTimeInterval = 0
        private static let silenceTimeoutSeconds: CFTimeInterval = 0.35
        private static let pollIntervalNanoseconds: UInt64 = 50_000_000

        init(onHoldChanged: @escaping (Bool) -> Void) {
            self.onHoldChanged = onHoldChanged
        }

        func attach(to scrollView: UIScrollView) {
            guard observedScrollView !== scrollView else { return }
            detach()
            observedScrollView = scrollView
            scrollView.panGestureRecognizer.addTarget(self, action: #selector(handlePan(_:)))
            // Deduplicate per-frame KVO callbacks synchronously on main thread to avoid per-frame Task allocations (R2-P2-6).
            contentOffsetObservation = scrollView.observe(\.contentOffset, options: [.new]) { [weak self] sv, _ in
                if Thread.isMainThread {
                    MainActor.assumeIsolated {
                        self?.handleObservedScrollOffsetChange(in: sv)
                    }
                } else {
                    Task { @MainActor [weak self] in
                        self?.handleObservedScrollOffsetChange(in: sv)
                    }
                }
            }
        }

        /// R3-P2-1: During active dragging, only hold without spawning/cancelling settle tasks.
        /// Start deceleration monitoring strictly when `!isDragging && isDecelerating`, using
        /// `lastScrollOffsetTimestamp` silence detection instead of a fixed 3.0s tick cap.
        internal func handleObservedScrollOffsetChange(
            in scrollView: UIScrollView,
            now: CFTimeInterval = CACurrentMediaTime()
        ) {
            lastScrollOffsetTimestamp = now
            if scrollView.isDragging {
                updateHeld(true)
                return
            }
            if scrollView.isDecelerating {
                updateHeld(true)
                scheduleDecelerationSettleWatch()
            }
        }

        internal var hasActiveSettleTask: Bool {
            settleTask != nil
        }

        func detach() {
            settleTask?.cancel()
            settleTask = nil
            contentOffsetObservation?.invalidate()
            contentOffsetObservation = nil
            observedScrollView?.panGestureRecognizer.removeTarget(self, action: #selector(handlePan(_:)))
            observedScrollView = nil
            updateHeld(false)
        }

        @objc private func handlePan(_ recognizer: UIPanGestureRecognizer) {
            handlePanState(recognizer.state)
        }

        internal func handlePanState(_ state: UIGestureRecognizer.State) {
            switch state {
            case .began, .changed:
                lastScrollOffsetTimestamp = CACurrentMediaTime()
                if settleTask != nil {
                    settleTask?.cancel()
                    settleTask = nil
                }
                updateHeld(true)
            case .ended, .cancelled, .failed:
                lastScrollOffsetTimestamp = CACurrentMediaTime()
                if let sv = observedScrollView, sv.isDragging || sv.isDecelerating {
                    updateHeld(true)
                    scheduleDecelerationSettleWatch()
                } else {
                    updateHeld(false)
                }
            default:
                break
            }
        }

        private func scheduleDecelerationSettleWatch() {
            guard settleTask == nil else { return }
            settleTask = Task { @MainActor [weak self] in
                // Polls ONLY after pan end or during deceleration (zero cost at rest).
                // Waits until `!sv.isDragging` AND (`!sv.isDecelerating || silentDuration >= silenceTimeoutSeconds`)
                // so a zero-velocity finger lift where UIKit momentarily still reports `isDragging == true`
                // always settles back to `isHeld = false` (P1-2). If the user grabs mid-deceleration,
                // `handlePanState(.began)` cancels this task cleanly.
                while !Task.isCancelled {
                    try? await Task.sleep(nanoseconds: Self.pollIntervalNanoseconds)
                    guard !Task.isCancelled, let self else { return }
                    guard let sv = self.observedScrollView else {
                        self.settleTask = nil
                        self.updateHeld(false)
                        return
                    }
                    let silentDuration = CACurrentMediaTime() - self.lastScrollOffsetTimestamp
                    if !sv.isDragging && (!sv.isDecelerating || silentDuration >= Self.silenceTimeoutSeconds) {
                        self.settleTask = nil
                        self.updateHeld(false)
                        return
                    }
                }
            }
        }

        private func updateHeld(_ held: Bool) {
            guard held != isCurrentlyHeld else { return }
            isCurrentlyHeld = held
            onHoldChanged(held)
        }
    }
}

internal final class HandWatchAnchorView: UIView {
    var onAttachScrollView: ((UIScrollView) -> Void)?
    private weak var lastFoundScrollView: UIScrollView?

    override func didMoveToSuperview() {
        super.didMoveToSuperview()
        locateScrollViewIfNeeded()
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        locateScrollViewIfNeeded()
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        locateScrollViewIfNeeded()
    }

    func locateScrollViewIfNeeded() {
        if let existing = lastFoundScrollView, existing.window != nil {
            onAttachScrollView?(existing)
            return
        }
        guard let found = findTargetScrollView() else { return }
        lastFoundScrollView = found
        onAttachScrollView?(found)
    }

    /// Searches ancestors first, then sibling/descendant subviews of enclosing container views
    /// so SwiftUI `List`'s sibling `UICollectionView`/`UITableView` is reliably discovered (P1-7).
    private func findTargetScrollView() -> UIScrollView? {
        var cursor: UIView? = superview
        while let current = cursor {
            if let sv = current as? UIScrollView {
                return sv
            }
            cursor = current.superview
        }

        var container: UIView? = superview
        for _ in 0..<4 {
            guard let host = container else { break }
            if let match = findBestScrollView(in: host) {
                return match
            }
            container = host.superview
        }
        return nil
    }

    private func findBestScrollView(in root: UIView) -> UIScrollView? {
        var queue: [UIView] = [root]
        var fallback: UIScrollView?
        while !queue.isEmpty {
            let current = queue.removeFirst()
            if current === self { continue }
            if let collectionOrTable = current as? UICollectionView {
                return collectionOrTable
            }
            if let table = current as? UITableView {
                return table
            }
            if let sv = current as? UIScrollView, fallback == nil {
                fallback = sv
            }
            queue.append(contentsOf: current.subviews)
        }
        return fallback
    }
}
