import SwiftUI

@main
struct FairyApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate
    @StateObject private var session = AppSessionController()
    @StateObject private var sceneCoordinator = ScenePhaseCoordinator()
    @Environment(\.scenePhase) private var scenePhase

    var body: some Scene {
        WindowGroup {
            RootContainerView(session: session)
                .tint(MonochromeTokens.accentPrimary)
                .onAppear {
                    FairyHaptics.warmUp()
                    sceneCoordinator.attach(to: session)
                }
                .task {
                    await session.restoreSessionIfPossible()
                }
                .onOpenURL { url in
                    session.handleIncomingURL(url)
                }
                .onChange(of: scenePhase) { _, newPhase in
                    sceneCoordinator.handleScenePhaseChange(newPhase)
                }
        }
    }
}

private struct RootContainerView: View {
    @ObservedObject var session: AppSessionController

    var body: some View {
        Group {
            switch session.rootRoute {
            case .auth:
                AuthView(session: session)
            case .accountGate:
                AuthGateView(session: session)
            case .main:
                DrawerRootView(session: session)
            }
        }
        .environment(\.locale, session.effectiveLocale)
        .background(WindowAppearanceAnchor(preference: session.appearancePreference))
        .animation(MonochromeTokens.interactiveSpring, value: session.rootRoute)
    }
}
