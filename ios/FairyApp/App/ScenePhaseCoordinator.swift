import Foundation
import Network
import SwiftUI

/// Observes `ScenePhase` transitions and `NWPathMonitor` connectivity changes
/// to enforce INV-4 (auto-recovery of half-open SSE streams and active run reconnection)
/// and INV-7 (immediate motion sensor teardown on background/inactive).
@MainActor
public final class ScenePhaseCoordinator: ObservableObject {
    private let monitor = NWPathMonitor()
    private let monitorQueue = DispatchQueue(label: "com.fairy.app.nwpathmonitor", qos: .utility)
    private var lastSatisfied: Bool?
    private var lastInterfaceSignature: String?
    private weak var session: AppSessionController?
    private var isMonitoring = false

    public init() {}

    public func attach(to session: AppSessionController) {
        self.session = session
        guard !isMonitoring else { return }
        isMonitoring = true

        monitor.pathUpdateHandler = { [weak self] path in
            let isSatisfied = (path.status == .satisfied)
            let signature = Self.interfaceSignature(for: path)
            Task { @MainActor [weak self] in
                guard let self else { return }
                let changed = (self.lastSatisfied != isSatisfied) || (self.lastInterfaceSignature != signature)
                let hadPrevious = (self.lastSatisfied != nil)
                self.lastSatisfied = isSatisfied
                self.lastInterfaceSignature = signature
                if hadPrevious && changed && isSatisfied {
                    await self.session?.handleForegroundOrNetworkRecovery()
                }
            }
        }
        monitor.start(queue: monitorQueue)
    }

    public func handleScenePhaseChange(_ phase: ScenePhase) {
        switch phase {
        case .active:
            FairyHaptics.warmUp()
            MotionParallaxManager.shared.setAppActive(true)
            Task { [weak self] in
                await self?.session?.handleForegroundOrNetworkRecovery()
            }
        case .inactive, .background:
            MotionParallaxManager.shared.setAppActive(false)
            session?.handleBackgroundTransition()
        @unknown default:
            break
        }
    }

    deinit {
        monitor.cancel()
    }

    private nonisolated static func interfaceSignature(for path: NWPath) -> String {
        var parts: [String] = []
        if path.usesInterfaceType(.wifi) { parts.append("wifi") }
        if path.usesInterfaceType(.cellular) { parts.append("cell") }
        if path.usesInterfaceType(.wiredEthernet) { parts.append("eth") }
        if path.usesInterfaceType(.other) { parts.append("other") }
        return parts.joined(separator: ",")
    }
}
