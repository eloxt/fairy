import AppKit
import SwiftUI

/// Native AppKit window controller hosting authentication (`LoginRegisterView`)
/// and three-state account gating (`AccountStatusGateView`).
@MainActor
public final class AuthGateWindowController: NSWindowController {
    private let session: AppSessionController
    private nonisolated let languageCoordinator: LanguageCoordinator
    private var hasPresentedOnce: Bool = false
    private nonisolated(unsafe) var languageObserverID: UUID?

    public init(session: AppSessionController) {
        self.session = session
        self.languageCoordinator = session.languageCoordinator

        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 480, height: 600),
            styleMask: [.titled, .closable, .miniaturizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("app.name")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = true
        window.minSize = NSSize(width: 440, height: 520)
        window.maxSize = NSSize(width: 560, height: 720)
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceCanvasNS
        window.isReleasedWhenClosed = false

        super.init(window: window)

        let rootView = AuthGateRootContainerView(session: session)
        let hostingController = NSHostingController(rootView: rootView)
        window.contentViewController = hostingController

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.window?.title = l10n.localized("app.name")
        }
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public func presentWindow() {
        guard let window else { return }
        if !hasPresentedOnce {
            hasPresentedOnce = true
            window.center()
        }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }
}

private struct AuthGateRootContainerView: View {
    let session: AppSessionController

    var body: some View {
        Group {
            switch session.rootRoute {
            case .accountGate:
                AccountStatusGateView(session: session)
            case .auth, .main:
                LoginRegisterView(session: session)
            }
        }
        .environment(\.locale, session.languageCoordinator.locale)
    }
}
