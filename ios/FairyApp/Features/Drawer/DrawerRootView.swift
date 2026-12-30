import Combine
import FairyCore
import SwiftUI
import UIKit

/// Pure geometry contract for `DrawerRootView` (`P0-1`), decoupling container safe areas
/// (Dynamic Island / status bar / home indicator) from the software keyboard so:
/// - Keyboard closed: `ChatView` spans full screen (`y = 0 ... screenHeight`), zero top/bottom gray bars,
///   38pt continuous corners flush with physical edges, and `ComposerBarView` clears `containerBottomInset`.
/// - Keyboard open: `ChatView` stays anchored at `y = 0`, shrinks bottom flush to the keyboard top edge
///   (`screenHeight - keyboardInset`), and drops `chatBottomSafeInset` to `0` so `ComposerBarView`
///   sits directly above the keyboard with zero occlusion and zero double safe-area offset.
public struct DrawerRootLayoutMetrics: Equatable, Sendable {
    public let screenWidth: CGFloat
    public let screenHeight: CGFloat
    public let drawerWidth: CGFloat
    public let safeAreaTop: CGFloat
    public let containerBottomInset: CGFloat
    public let keyboardInset: CGFloat
    public let isKeyboardVisible: Bool
    public let chatSurfaceHeight: CGFloat
    public let chatBottomSafeInset: CGFloat
    public let chatHeaderTopOffset: CGFloat

    public static func compute(
        containerSize: CGSize,
        fullScreenHeight: CGFloat,
        windowSafeAreaTop: CGFloat,
        windowSafeAreaBottom: CGFloat
    ) -> DrawerRootLayoutMetrics {
        let width = max(0, containerSize.width)
        let top = max(0, windowSafeAreaTop)
        let containerBottom = max(0, windowSafeAreaBottom)
        let fullH = max(max(0, fullScreenHeight), max(0, containerSize.height))
        let containerH = max(0, containerSize.height)
        let keyboardInset = max(0, fullH - containerH)
        let keyboardVisible = keyboardInset > 1.0
        let chatH = keyboardVisible ? containerH : fullH
        let chatBottom = keyboardVisible ? 0 : containerBottom

        return DrawerRootLayoutMetrics(
            screenWidth: width,
            screenHeight: fullH,
            drawerWidth: DrawerRootView.drawerWidth(for: width),
            safeAreaTop: top,
            containerBottomInset: containerBottom,
            keyboardInset: keyboardInset,
            isKeyboardVisible: keyboardVisible,
            chatSurfaceHeight: chatH,
            chatBottomSafeInset: chatBottom,
            chatHeaderTopOffset: top + 6
        )
    }
}

/// Single-root direct-chat + left slide-over drawer container replacing legacy `HomeView` push navigation.
///
/// Implements the Alma postmortem guardrails:
/// - `PM-366`: Locks `ChatView` internal width to full screen; animates only horizontal `offset`, corner radius, shadow, and scrim.
/// - `PM-427` / `PM-701`: UIKit `UIPanGestureRecognizer` for `x0 ∈ [0, 28pt]` open & open-state left-swipe close; resigns first responder on same frame as open start.
/// - `PM-645`: Enforces `.id(activeBotID)` on `ChatView` with isolated per-bot drafts.
/// - `PM-726` / `P2-6`: Uses non-`@ObservedObject` session references with targeted Combine subscriptions on low-frequency
///   navigation properties so 30Hz streaming in `ledgersByBotID` never invalidates `DrawerRootView` or `DrawerSheetHost`.
/// - `PM-744` / `P0-1`: Strictly separates `.ignoresSafeArea(.container, edges: .all)` from `.keyboard` so
///   `ChatView` is always pinned at `y = 0` with single-injected `safeAreaTop` and zero keyboard occlusion.
public struct DrawerRootView: View {
    public let session: AppSessionController
    @Environment(\.colorScheme) private var colorScheme

    // Targeted low-frequency navigation mirrors (P2-6: isolated from 30Hz chat streaming)
    @State private var activeBotID: String?
    @State private var isDrawerOpen: Bool
    @State private var localeCode: String
    @State private var windowSafeAreaInsets: UIEdgeInsets
    @State private var fullScreenHeight: CGFloat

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
        _activeBotID = State(initialValue: session.activeBotID)
        _isDrawerOpen = State(initialValue: session.isDrawerOpen)
        _localeCode = State(initialValue: session.resolvedBundleCode)
        let initialMetrics = Self.currentKeyWindowMetrics()
        _windowSafeAreaInsets = State(initialValue: initialMetrics.safeAreaInsets)
        _fullScreenHeight = State(initialValue: initialMetrics.boundsHeight)
    }

    /// `W_drawer = min(312pt, floor(screenWidth * 0.74))` per `fairy-ios-ui-spec-v2-0.md`.
    public nonisolated static func drawerWidth(for screenWidth: CGFloat) -> CGFloat {
        min(312, floor(screenWidth * 0.74))
    }

    private static func currentKeyWindowMetrics() -> (safeAreaInsets: UIEdgeInsets, boundsHeight: CGFloat) {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let window = scenes.flatMap(\.windows).first(where: \.isKeyWindow)
            ?? scenes.first?.windows.first
        if let window {
            return (window.safeAreaInsets, window.bounds.height)
        }
        return (.zero, 0)
    }

    private var drawerSpring: Animation {
        .spring(response: 0.28, dampingFraction: 0.90)
    }

    private var effectiveProgress: CGFloat {
        let raw = dragProgress ?? (isDrawerOpen ? 1.0 : 0.0)
        return min(1.0, max(0.0, raw))
    }

    public var body: some View {
        ZStack(alignment: .topLeading) {
            // Layer 0: Full-bleed drawer backdrop (ignores container + keyboard so rounded corners never flash)
            MonochromeTokens.surfaceGrouped
                .ignoresSafeArea(.all)

            // Layer 1: Left slide-over bot drawer spanning full physical height (`y = 0 ... screenHeight`)
            GeometryReader { fullGeo in
                let drawerW = Self.drawerWidth(for: fullGeo.size.width)
                let progress = effectiveProgress

                BotDrawerView(
                    session: session,
                    safeAreaTop: windowSafeAreaInsets.top,
                    safeAreaBottom: windowSafeAreaInsets.bottom,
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
                .frame(width: drawerW, height: fullGeo.size.height, alignment: .topLeading)
                .opacity(Double(max(0.25, progress)))
                .allowsHitTesting(progress > 0.2)
                .onAppear {
                    if fullGeo.size.height > 0 {
                        fullScreenHeight = fullGeo.size.height
                    }
                }
                .onChange(of: fullGeo.size.height) { _, newHeight in
                    if newHeight > 0 {
                        fullScreenHeight = newHeight
                    }
                }
            }
            .ignoresSafeArea(.all)

            // Layer 2: Right full-screen direct-chat surface.
            // Ignores ONLY `.container` safe area — NEVER `.keyboard`!
            // Always pinned at `y = 0` via `.topLeading`; shrinks cleanly to keyboard top when keyboard opens.
            GeometryReader { chatGeo in
                let metrics = DrawerRootLayoutMetrics.compute(
                    containerSize: chatGeo.size,
                    fullScreenHeight: max(fullScreenHeight, chatGeo.size.height),
                    windowSafeAreaTop: windowSafeAreaInsets.top,
                    windowSafeAreaBottom: windowSafeAreaInsets.bottom
                )
                let progress = effectiveProgress
                let cornerRadius = progress * 38.0
                let shadowOpacity = (colorScheme == .dark ? 0.48 : 0.12) * Double(progress)
                let scrimOpacity = (colorScheme == .dark ? 0.16 : 0.04) * Double(progress)

                ZStack(alignment: .topLeading) {
                    ZStack(alignment: .topLeading) {
                        if let activeBotID {
                            ChatView(
                                session: session,
                                botID: activeBotID,
                                safeAreaTop: metrics.safeAreaTop,
                                safeAreaBottom: metrics.chatBottomSafeInset,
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
                                .allowsHitTesting(false)
                        }
                    }
                    .frame(width: metrics.screenWidth, height: metrics.chatSurfaceHeight, alignment: .topLeading)
                    .allowsHitTesting(progress <= 0.01)
                    .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
                    .shadow(
                        color: Color.black.opacity(shadowOpacity),
                        radius: progress > 0.01 ? 14 : 0,
                        x: progress > 0.01 ? -6 : 0,
                        y: 0
                    )
                    .offset(x: progress * metrics.drawerWidth)

                    // Tap-to-close overlay over exposed right chat strip while drawer is open
                    if progress > 0.01 {
                        Color.clear
                            .contentShape(Rectangle())
                            .frame(
                                width: max(44, metrics.screenWidth - metrics.drawerWidth),
                                height: metrics.chatSurfaceHeight
                            )
                            .offset(x: progress * metrics.drawerWidth)
                            .onTapGesture {
                                closeDrawer()
                            }
                            .accessibilityLabel(FairyL10n.string("drawer.close", locale: localeCode))
                            .accessibilityAddTraits(.isButton)
                    }
                }
                .frame(width: chatGeo.size.width, height: chatGeo.size.height, alignment: .topLeading)
                .background(
                    DrawerEdgePanInstaller(
                        isDrawerOpen: isDrawerOpen,
                        drawerWidth: metrics.drawerWidth,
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
            }
            .ignoresSafeArea(.container, edges: .all)
        }
        // Observe host UIWindow hardware safe-area insets (independent of software keyboard)
        .background(
            WindowSafeAreaReader { insets, boundsHeight in
                if windowSafeAreaInsets != insets {
                    windowSafeAreaInsets = insets
                }
                if boundsHeight > 0 && fullScreenHeight != boundsHeight {
                    fullScreenHeight = boundsHeight
                }
            }
            .frame(width: 0, height: 0)
            .allowsHitTesting(false)
        )
        // PM-726 & P2-6: Isolated sheet host completely decoupled from 30Hz streaming re-renders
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
        .onAppear {
            activeBotID = session.activeBotID
            isDrawerOpen = session.isDrawerOpen
            localeCode = session.resolvedBundleCode
            if session.activeBotID == nil && !session.bots.isEmpty {
                activeBotID = session.resolveActiveBotID()
            }
        }
        .onReceive(session.$activeBotID.removeDuplicates()) { nextID in
            activeBotID = nextID
        }
        .onReceive(session.$isDrawerOpen.removeDuplicates()) { nextOpen in
            isDrawerOpen = nextOpen
        }
        .onReceive(session.$bots.map(\.isEmpty).removeDuplicates()) { isEmpty in
            if !isEmpty && session.activeBotID == nil {
                activeBotID = session.resolveActiveBotID()
            }
        }
        .onReceive(session.$uiLanguage.removeDuplicates()) { _ in
            localeCode = session.resolvedBundleCode
        }
    }

    private var bootstrappingPlaceholder: some View {
        ZStack {
            MonochromeTokens.surfaceCanvas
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

    /// Isolated sheet container (`PM-726` / `P2-6`) hosting Settings, Connections, BotDetail, GlobalSearch,
    /// NewBot, and ShareTargetSheet with plain `let session` so 30Hz streaming in `ledgersByBotID`
    /// triggers zero sheet-host body re-evaluations.
    private struct DrawerSheetHost: View {
        let session: AppSessionController
        @Binding var activeSheet: ActiveSheet?
        let onCloseDrawer: () -> Void

        @State private var presentedShareBatch: ResolvedShareBatch?

        init(
            session: AppSessionController,
            activeSheet: Binding<ActiveSheet?>,
            onCloseDrawer: @escaping () -> Void
        ) {
            self.session = session
            self._activeSheet = activeSheet
            self.onCloseDrawer = onCloseDrawer
            self._presentedShareBatch = State(initialValue: session.activeShareBatch)
        }

        var body: some View {
            Color.clear
                .onReceive(session.$activeShareBatch.removeDuplicates()) { batch in
                    presentedShareBatch = batch
                }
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
                        get: { presentedShareBatch },
                        set: { newValue in
                            presentedShareBatch = newValue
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

/// Reads the host `UIWindow`'s hardware safe-area insets (`top` / `bottom`) and physical bounds height
/// independently of SwiftUI's software-keyboard safe-area merging.
private struct WindowSafeAreaReader: UIViewRepresentable {
    let onChange: (UIEdgeInsets, CGFloat) -> Void

    func makeUIView(context: Context) -> ReaderView {
        let view = ReaderView()
        view.backgroundColor = .clear
        view.isUserInteractionEnabled = false
        view.onChange = onChange
        return view
    }

    func updateUIView(_ uiView: ReaderView, context: Context) {
        uiView.onChange = onChange
        uiView.reportMetrics()
    }

    final class ReaderView: UIView {
        var onChange: ((UIEdgeInsets, CGFloat) -> Void)?
        private var lastInsets: UIEdgeInsets?
        private var lastHeight: CGFloat = -1

        override func didMoveToWindow() {
            super.didMoveToWindow()
            reportMetrics()
        }

        override func safeAreaInsetsDidChange() {
            super.safeAreaInsetsDidChange()
            reportMetrics()
        }

        override func layoutSubviews() {
            super.layoutSubviews()
            reportMetrics()
        }

        func reportMetrics() {
            guard let window else { return }
            let insets = window.safeAreaInsets
            let height = window.bounds.height
            guard insets != lastInsets || abs(height - lastHeight) > 0.5 else { return }
            lastInsets = insets
            lastHeight = height
            DispatchQueue.main.async { [weak self] in
                self?.onChange?(insets, height)
            }
        }
    }
}

/// UIKit `UIPanGestureRecognizer` installer (`PM-427` & `PM-701`):
/// - When closed: triggers strictly on left edge `x0 ∈ [0, 28pt]`, rightward `vx > 0`, `abs(vx) >= 1.35 * abs(vy)`.
/// - When open: triggers on horizontal swipe left (or drag anywhere across the exposed chat strip).
/// - Zero conflict with `SwipeReplyOverlay` (`edgeExclusion = 28pt`, `vx < 0`) and vertical scrolling.
internal struct DrawerEdgePanInstaller: UIViewRepresentable {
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
        view.onAttachToWindow = { [weak coordinator = context.coordinator] window in
            coordinator?.attach(to: window)
        }
        return view
    }

    func updateUIView(_ uiView: DrawerPanAnchorView, context: Context) {
        context.coordinator.isDrawerOpen = isDrawerOpen
        context.coordinator.drawerWidth = drawerWidth
        context.coordinator.onBegan = onBegan
        context.coordinator.onChanged = onChanged
        context.coordinator.onEnded = onEnded
        if let window = uiView.window {
            context.coordinator.attach(to: window)
        }
    }

    static func dismantleUIView(_ uiView: DrawerPanAnchorView, coordinator: Coordinator) {
        coordinator.detach()
    }

    final class DrawerPanAnchorView: UIView {
        var onAttachToWindow: ((UIWindow) -> Void)?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            if let window {
                onAttachToWindow?(window)
            }
        }
    }

    @MainActor
    final class Coordinator: NSObject, UIGestureRecognizerDelegate {
        var isDrawerOpen: Bool
        var drawerWidth: CGFloat
        var onBegan: () -> Void
        var onChanged: (CGFloat) -> Void
        var onEnded: (CGFloat, CGFloat) -> Void

        private weak var attachedWindow: UIWindow?
        private var panRecognizer: UIPanGestureRecognizer?
        private var startProgress: CGFloat = 0

        internal var installedPanRecognizer: UIPanGestureRecognizer? {
            panRecognizer
        }

        init(
            isDrawerOpen: Bool,
            drawerWidth: CGFloat,
            onBegan: @escaping () -> Void,
            onChanged: @escaping (CGFloat) -> Void,
            onEnded: @escaping (CGFloat, CGFloat) -> Void
        ) {
            self.isDrawerOpen = isDrawerOpen
            self.drawerWidth = drawerWidth
            self.onBegan = onBegan
            self.onChanged = onChanged
            self.onEnded = onEnded
        }

        func attach(to window: UIWindow) {
            guard attachedWindow !== window else { return }
            detach()
            let pan = UIPanGestureRecognizer(target: self, action: #selector(handlePan(_:)))
            pan.cancelsTouchesInView = true
            pan.delegate = self
            window.addGestureRecognizer(pan)
            self.attachedWindow = window
            self.panRecognizer = pan
        }

        func detach() {
            if let pan = panRecognizer, let window = attachedWindow {
                window.removeGestureRecognizer(pan)
            }
            panRecognizer = nil
            attachedWindow = nil
        }

        func gestureRecognizerShouldBegin(_ gestureRecognizer: UIGestureRecognizer) -> Bool {
            guard let pan = gestureRecognizer as? UIPanGestureRecognizer,
                  let window = attachedWindow else {
                return false
            }
            // Do not hijack gestures when a modal sheet / fullScreenCover is presented on top.
            if let rootVC = window.rootViewController, rootVC.presentedViewController != nil {
                return false
            }

            let location = pan.location(in: window)
            let velocity = pan.velocity(in: window)
            guard abs(velocity.x) >= abs(velocity.y) * 1.35 else { return false }

            if isDrawerOpen {
                return velocity.x < 0
            } else {
                return location.x >= 0 && location.x <= 28 && velocity.x > 0
            }
        }

        func gestureRecognizer(
            _ gestureRecognizer: UIGestureRecognizer,
            shouldRecognizeSimultaneouslyWith otherGestureRecognizer: UIGestureRecognizer
        ) -> Bool {
            false
        }

        @objc private func handlePan(_ recognizer: UIPanGestureRecognizer) {
            guard let window = attachedWindow, drawerWidth > 0 else { return }
            let translationX = recognizer.translation(in: window).x
            let velocityX = recognizer.velocity(in: window).x

            switch recognizer.state {
            case .began:
                startProgress = isDrawerOpen ? 1.0 : 0.0
                if !isDrawerOpen {
                    onBegan()
                }
            case .changed:
                let next = min(1.0, max(0.0, startProgress + (translationX / drawerWidth)))
                onChanged(next)
            case .ended, .cancelled, .failed:
                let final = min(1.0, max(0.0, startProgress + (translationX / drawerWidth)))
                onEnded(final, velocityX)
            default:
                break
            }
        }
    }
}
