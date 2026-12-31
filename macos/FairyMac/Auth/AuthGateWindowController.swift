import AppKit
import SwiftUI

/// Native AppKit window controller hosting authentication (`LoginRegisterView`)
/// and three-state account gating (`AccountStatusGateView`).
@MainActor
public final class AuthGateWindowController: NSWindowController {
    public static let defaultWindowSize = NSSize(width: 480, height: 600)
    public static let minimumWindowSize = NSSize(width: 440, height: 520)
    public static let maximumWindowSize = NSSize(width: 560, height: 720)

    private let session: AppSessionController
    private nonisolated let languageCoordinator: LanguageCoordinator
    private let hostingController: NSHostingController<AuthGateRootContainerView>
    private var hasPresentedOnce: Bool = false
    private nonisolated(unsafe) var languageObserverID: UUID?

    var hasEmptySizingOptionsForTesting: Bool { hostingController.sizingOptions.isEmpty }
    var hasEmptySafeAreaRegionsForTesting: Bool { hostingController.safeAreaRegions.isEmpty }

    public init(
        session: AppSessionController,
        initialLoginMode: LoginRegisterView.Mode = .login
    ) {
        self.session = session
        self.languageCoordinator = session.languageCoordinator

        let window = NSWindow(
            contentRect: NSRect(origin: .zero, size: Self.defaultWindowSize),
            styleMask: [.titled, .closable, .miniaturizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("app.name")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.titlebarSeparatorStyle = .none
        window.toolbarStyle = .unified
        window.isMovableByWindowBackground = true
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceCanvasNS
        window.isReleasedWhenClosed = false

        let chromeToolbar = NSToolbar(identifier: NSToolbar.Identifier("com.eloxt.fairy.auth.toolbar"))
        chromeToolbar.displayMode = .iconOnly
        chromeToolbar.showsBaselineSeparator = false
        chromeToolbar.allowsUserCustomization = false
        chromeToolbar.autosavesConfiguration = false
        window.toolbar = chromeToolbar

        let rootView = AuthGateRootContainerView(
            session: session,
            initialLoginMode: initialLoginMode
        )
        let hostingController = NSHostingController(rootView: rootView)
        hostingController.sizingOptions = []
        hostingController.safeAreaRegions = []
        self.hostingController = hostingController

        super.init(window: window)

        window.contentViewController = hostingController
        window.setContentSize(Self.defaultWindowSize)
        window.minSize = Self.minimumWindowSize
        let minDelta = window.minSize.height - Self.minimumWindowSize.height
        if minDelta != 0 {
            window.minSize = NSSize(
                width: Self.minimumWindowSize.width,
                height: max(0, Self.minimumWindowSize.height - minDelta)
            )
        }
        window.maxSize = Self.maximumWindowSize
        let maxDelta = window.maxSize.height - Self.maximumWindowSize.height
        if maxDelta != 0 {
            window.maxSize = NSSize(
                width: Self.maximumWindowSize.width,
                height: max(0, Self.maximumWindowSize.height - maxDelta)
            )
        }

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
        let contentSize = window.contentRect(forFrameRect: window.frame).size
        let didRestoreCollapsedSize: Bool
        if contentSize.width < Self.minimumWindowSize.width
            || contentSize.height < Self.minimumWindowSize.height
        {
            window.setContentSize(Self.defaultWindowSize)
            window.center()
            didRestoreCollapsedSize = true
        } else {
            didRestoreCollapsedSize = false
        }

        if !hasPresentedOnce {
            hasPresentedOnce = true
            if !didRestoreCollapsedSize {
                window.center()
            }
        }

        let isRunningUnitTests = ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
        if isRunningUnitTests {
            window.orderBack(nil)
        } else {
            window.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
        }
    }
}

private struct AuthGateRootContainerView: View {
    let session: AppSessionController
    let initialLoginMode: LoginRegisterView.Mode

    var body: some View {
        Group {
            switch session.rootRoute {
            case .accountGate:
                AccountStatusGateView(session: session)
            case .auth, .main:
                LoginRegisterView(session: session, initialMode: initialLoginMode)
            }
        }
        .frame(
            minWidth: AuthGateWindowController.minimumWindowSize.width,
            idealWidth: AuthGateWindowController.defaultWindowSize.width,
            maxWidth: .infinity,
            minHeight: AuthGateWindowController.minimumWindowSize.height,
            idealHeight: AuthGateWindowController.defaultWindowSize.height,
            maxHeight: .infinity
        )
        .fairyNativeAccentGuard()
        .environment(\.locale, session.languageCoordinator.locale)
    }
}
