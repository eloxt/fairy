import FairyCore
import SwiftUI
import UIKit

/// Single-root direct-chat + left slide-over drawer container replacing legacy `HomeView` push navigation.
///
/// Implements the Alma postmortem guardrails:
/// - `PM-366`: Locks `ChatView` internal size to full screen; animates only horizontal `offset`, corner radius, shadow, and scrim.
/// - `PM-427` / `PM-701`: UIKit `UIPanGestureRecognizer` for `x0 ∈ [0, 28pt]` open & open-state left-swipe close; resigns first responder on same frame as open start.
/// - `PM-645`: Enforces `.id(activeBotID)` on `ChatView` with isolated per-bot drafts.
/// - `PM-726`: Hosts all sheets on an isolated sheet node so high-frequency chat streaming never disrupts modals.
/// - `PM-744`: Computes all safe-area insets dynamically from `GeometryReader`.
public struct DrawerRootView: View {
    @ObservedObject public var session: AppSessionController
    @Environment(\.colorScheme) private var colorScheme

    @State private var dragProgress: CGFloat?
    @State private var activeSheet: ActiveSheet?

    private enum ActiveSheet: Identifiable, Equatable {
        case settings
        case connections
        case search
        case newBot
        case botDetail(String)

        var id: String {
            switch self {
            case .settings: return "settings"
            case .connections: return "connections"
            case .search: return "search"
            case .newBot: return "newBot"
            case .botDetail(let botID): return "botDetail:\(botID)"
            }
        }
    }

    public init(session: AppSessionController) {
        self.session = session
    }

    /// `W_drawer = min(312pt, floor(screenWidth * 0.74))` per `fairy-ios-ui-spec-v2-0.md`.
    public static func drawerWidth(for screenWidth: CGFloat) -> CGFloat {
        min(312, floor(screenWidth * 0.74))
    }

    private var drawerSpring: Animation {
        .spring(response: 0.28, dampingFraction: 0.90)
    }

    private var effectiveProgress: CGFloat {
        let raw = dragProgress ?? (session.isDrawerOpen ? 1.0 : 0.0)
        return min(1.0, max(0.0, raw))
    }

    public var body: some View {
        GeometryReader { geo in
            let drawerW = Self.drawerWidth(for: geo.size.width)
            let progress = effectiveProgress
            let cornerRadius = progress * 38.0
            let shadowOpacity = (colorScheme == .dark ? 0.48 : 0.12) * Double(progress)
            let scrimOpacity = (colorScheme == .dark ? 0.16 : 0.04) * Double(progress)

            ZStack(alignment: .leading) {
                MonochromeTokens.surfaceGrouped
                    .ignoresSafeArea()

                // Left slide-over bot drawer
                BotDrawerView(
                    session: session,
                    safeAreaTop: geo.safeAreaInsets.top,
                    safeAreaBottom: geo.safeAreaInsets.bottom,
                    onSelectBot: { botID in
                        FairyHaptics.selection()
                        withAnimation(drawerSpring) {
                            session.selectBot(id: botID, closeDrawer: true)
                            dragProgress = nil
                        }
                    },
                    onOpenSearch: {
                        FairyHaptics.selection()
                        activeSheet = .search
                    },
                    onOpenNewBot: {
                        FairyHaptics.selection()
                        activeSheet = .newBot
                    },
                    onOpenSettings: {
                        FairyHaptics.selection()
                        activeSheet = .settings
                    },
                    onOpenConnections: {
                        FairyHaptics.selection()
                        activeSheet = .connections
                    }
                )
                .frame(width: drawerW, height: geo.size.height)
                .opacity(Double(max(0.25, progress)))
                .allowsHitTesting(progress > 0.2)

                // Right full-screen direct-chat surface (PM-366 locked internal frame size)
                ZStack {
                    if let activeBotID = session.activeBotID {
                        ChatView(
                            session: session,
                            botID: activeBotID,
                            safeAreaTop: geo.safeAreaInsets.top,
                            onOpenDrawer: openDrawer,
                            onOpenBotDetail: { botID in
                                activeSheet = .botDetail(botID)
                            }
                        )
                        .id(activeBotID)
                    } else {
                        bootstrappingPlaceholder
                    }

                    if progress > 0.005 {
                        Color.black.opacity(scrimOpacity)
                            .ignoresSafeArea()
                            .allowsHitTesting(false)
                    }
                }
                .frame(width: geo.size.width, height: geo.size.height)
                .allowsHitTesting(progress <= 0.01)
                .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
                .shadow(
                    color: Color.black.opacity(shadowOpacity),
                    radius: progress > 0.01 ? 14 : 0,
                    x: progress > 0.01 ? -6 : 0,
                    y: 0
                )
                .offset(x: progress * drawerW)

                // Tap-to-close overlay over exposed right chat strip while drawer is open
                if progress > 0.01 {
                    Color.clear
                        .contentShape(Rectangle())
                        .frame(width: max(44, geo.size.width - drawerW), height: geo.size.height)
                        .offset(x: progress * drawerW)
                        .onTapGesture {
                            closeDrawer()
                        }
                        .accessibilityLabel(FairyL10n.string("drawer.close", locale: session.resolvedBundleCode))
                        .accessibilityAddTraits(.isButton)
                }
            }
            .ignoresSafeArea()
            .background(
                DrawerEdgePanInstaller(
                    isDrawerOpen: session.isDrawerOpen,
                    drawerWidth: drawerW,
                    onBegan: {
                        Self.resignFirstResponderImmediately()
                    },
                    onChanged: { nextProgress in
                        dragProgress = nextProgress
                    },
                    onEnded: { finalProgress, velocityX in
                        let shouldOpen: Bool
                        if velocityX > 450 {
                            shouldOpen = true
                        } else if velocityX < -450 {
                            shouldOpen = false
                        } else {
                            shouldOpen = finalProgress > 0.35
                        }
                        withAnimation(drawerSpring) {
                            session.isDrawerOpen = shouldOpen
                            dragProgress = nil
                        }
                    }
                )
                .allowsHitTesting(false)
            )
            // PM-726: Isolated sheet host decoupled from ChatView streaming re-renders
            .background(
                DrawerSheetHost(
                    session: session,
                    activeSheet: $activeSheet,
                    onCloseDrawer: {
                        withAnimation(drawerSpring) {
                            session.isDrawerOpen = false
                            dragProgress = nil
                        }
                    }
                )
                .frame(width: 0, height: 0)
            )
        }
        .onAppear {
            if session.activeBotID == nil && !session.bots.isEmpty {
                _ = session.resolveActiveBotID()
            }
        }
        .onChange(of: session.bots) { _, _ in
            if session.activeBotID == nil && !session.bots.isEmpty {
                _ = session.resolveActiveBotID()
            }
        }
    }

    private var bootstrappingPlaceholder: some View {
        ZStack {
            MonochromeTokens.surfaceCanvas.ignoresSafeArea()
            VStack(spacing: 14) {
                FairyBrandMarkView(size: 52, cornerRadius: 13)
                ProgressView()
                    .tint(MonochromeTokens.inkMuted)
            }
        }
    }

    private func openDrawer() {
        Self.resignFirstResponderImmediately()
        FairyHaptics.selection()
        withAnimation(drawerSpring) {
            session.isDrawerOpen = true
            dragProgress = nil
        }
    }

    private func closeDrawer() {
        FairyHaptics.selection()
        withAnimation(drawerSpring) {
            session.isDrawerOpen = false
            dragProgress = nil
        }
    }

    public static func resignFirstResponderImmediately() {
        UIApplication.shared.sendAction(
            #selector(UIResponder.resignFirstResponder),
            to: nil,
            from: nil,
            for: nil
        )
    }

    /// Isolated sheet container (`PM-726`) hosting Settings, Connections, BotDetail, GlobalSearch,
    /// NewBot, and ShareTargetSheet independently of ChatView's high-frequency message updates.
    private struct DrawerSheetHost: View {
        @ObservedObject var session: AppSessionController
        @Binding var activeSheet: ActiveSheet?
        let onCloseDrawer: () -> Void

        var body: some View {
            Color.clear
                .sheet(item: $activeSheet) { sheet in
                    switch sheet {
                    case .settings:
                        SettingsSheet(session: session)
                    case .connections:
                        ConnectionsSheet(session: session)
                    case .search:
                        GlobalSearchView(session: session) { botID, aroundSeq in
                            activeSheet = nil
                            onCloseDrawer()
                            session.selectBot(id: botID, targetSeq: aroundSeq, closeDrawer: true)
                        }
                    case .newBot:
                        NewBotSheet(session: session) { created in
                            activeSheet = nil
                            onCloseDrawer()
                            session.selectBot(id: created.id, closeDrawer: true)
                        }
                    case .botDetail(let botID):
                        BotDetailSheet(session: session, botID: botID)
                    }
                }
                .sheet(
                    item: Binding(
                        get: { session.activeShareBatch },
                        set: { newValue in
                            if newValue == nil {
                                session.dismissActiveShareBatch(deleteBatch: true)
                            }
                        }
                    )
                ) { batch in
                    ShareTargetSheet(session: session, batch: batch)
                }
        }
    }
}

/// UIKit `UIPanGestureRecognizer` installer (`PM-427` & `PM-701`):
/// - When closed: triggers strictly on left edge `x0 ∈ [0, 28pt]`, rightward `vx > 0`, `abs(vx) >= 1.35 * abs(vy)`.
/// - When open: triggers on horizontal swipe left (or drag anywhere across the exposed chat strip).
/// - Zero conflict with `SwipeReplyOverlay` (`edgeExclusion = 28pt`, `vx < 0`) and vertical scrolling.
private struct DrawerEdgePanInstaller: UIViewRepresentable {
    let isDrawerOpen: Bool
    let drawerWidth: CGFloat
    let onBegan: () -> Void
    let onChanged: (CGFloat) -> Void
    let onEnded: (CGFloat, CGFloat) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(
            isDrawerOpen: isDrawerOpen,
            drawerWidth: drawerWidth,
            onBegan: onBegan,
            onChanged: onChanged,
            onEnded: onEnded
        )
    }

    func makeUIView(context: Context) -> DrawerPanAnchorView {
        let view = DrawerPanAnchorView()
        view.backgroundColor = .clear
        view.isUserInteractionEnabled = false
        view.onWindowAttach = { [weak coordinator = context.coordinator] host in
            coordinator?.attachIfNeeded(to: host)
        }
        return view
    }

    func updateUIView(_ uiView: DrawerPanAnchorView, context: Context) {
        context.coordinator.isDrawerOpen = isDrawerOpen
        context.coordinator.drawerWidth = max(1, drawerWidth)
        context.coordinator.onBegan = onBegan
        context.coordinator.onChanged = onChanged
        context.coordinator.onEnded = onEnded
        uiView.locateHostIfNeeded()
    }

    static func dismantleUIView(_ uiView: DrawerPanAnchorView, coordinator: Coordinator) {
        coordinator.detach()
    }

    @MainActor
    final class Coordinator: NSObject, UIGestureRecognizerDelegate {
        var isDrawerOpen: Bool
        var drawerWidth: CGFloat
        var onBegan: () -> Void
        var onChanged: (CGFloat) -> Void
        var onEnded: (CGFloat, CGFloat) -> Void

        private weak var attachedView: UIView?
        private var panRecognizer: UIPanGestureRecognizer?
        private var startProgress: CGFloat = 0

        init(
            isDrawerOpen: Bool,
            drawerWidth: CGFloat,
            onBegan: @escaping () -> Void,
            onChanged: @escaping (CGFloat) -> Void,
            onEnded: @escaping (CGFloat, CGFloat) -> Void
        ) {
            self.isDrawerOpen = isDrawerOpen
            self.drawerWidth = max(1, drawerWidth)
            self.onBegan = onBegan
            self.onChanged = onChanged
            self.onEnded = onEnded
        }

        func attachIfNeeded(to host: UIView) {
            guard attachedView !== host else { return }
            detach()
            let pan = UIPanGestureRecognizer(target: self, action: #selector(handlePan(_:)))
            pan.maximumNumberOfTouches = 1
            pan.cancelsTouchesInView = true
            pan.delegate = self
            host.addGestureRecognizer(pan)
            attachedView = host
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
                  let view = attachedView else {
                return false
            }
            let location = pan.location(in: view)
            let velocity = pan.velocity(in: view)
            let absVX = abs(velocity.x)
            let absVY = abs(velocity.y)

            if !isDrawerOpen {
                // Strictly left-edge right-swipe open (`x0 ∈ [0, 28pt]`, `vx > 0`, `|vx| >= 1.35 * |vy|`)
                return location.x >= 0
                    && location.x <= 28
                    && velocity.x > 0
                    && absVX >= 1.35 * absVY
            } else {
                // Open state: horizontal swipe to close (`vx < 0`, `|vx| >= 1.2 * |vy|`)
                return velocity.x < 0 && absVX >= 1.2 * absVY
            }
        }

        func gestureRecognizer(
            _ gestureRecognizer: UIGestureRecognizer,
            shouldRecognizeSimultaneouslyWith otherGestureRecognizer: UIGestureRecognizer
        ) -> Bool {
            false
        }

        @objc private func handlePan(_ pan: UIPanGestureRecognizer) {
            guard let view = attachedView else { return }
            let translationX = pan.translation(in: view).x
            let velocityX = pan.velocity(in: view).x
            let width = max(1, drawerWidth)

            switch pan.state {
            case .began:
                startProgress = isDrawerOpen ? 1.0 : 0.0
                onBegan()
                let initial = min(1.0, max(0.0, startProgress + translationX / width))
                onChanged(initial)
            case .changed:
                let progress = min(1.0, max(0.0, startProgress + translationX / width))
                onChanged(progress)
            case .ended, .cancelled, .failed:
                let progress = min(1.0, max(0.0, startProgress + translationX / width))
                onEnded(progress, velocityX)
            default:
                break
            }
        }
    }
}

private final class DrawerPanAnchorView: UIView {
    var onWindowAttach: ((UIView) -> Void)?

    override func didMoveToWindow() {
        super.didMoveToWindow()
        locateHostIfNeeded()
    }

    override func didMoveToSuperview() {
        super.didMoveToSuperview()
        locateHostIfNeeded()
    }

    func locateHostIfNeeded() {
        guard window != nil else { return }
        // Attach to the nearest hosting controller root view (or superview fallback)
        var cursor: UIView? = superview
        var best: UIView? = superview
        while let current = cursor {
            best = current
            if current.next is UIViewController {
                break
            }
            cursor = current.superview
        }
        if let target = best {
            onWindowAttach?(target)
        }
    }
}
