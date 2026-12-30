import CoreMotion
import FairyCore
import Foundation
import UIKit

/// Reference-counted `CMMotionManager` controller exclusively for Hero 3D avatar slots
/// (BotDetail 64pt, Chat Empty Hero 64pt, NewBot Preview 96pt).
/// Strictly forbidden on Home list, top bar capsule, and 2x7 picker tiles.
/// Stops immediately on `onDisappear`, `scenePhase != .active`, Low Power Mode, or Reduce Motion.
@MainActor
public final class MotionParallaxManager: ObservableObject {
    public static let shared = MotionParallaxManager()

    @Published public private(set) var rawYawDeg: Double = 0
    @Published public private(set) var rawPitchDeg: Double = 0
    @Published public private(set) var isRunning: Bool = false

    private let motionManager = CMMotionManager()
    private var activeSubscribers: Set<UUID> = []
    private var isAppActive: Bool = true
    private var baseRoll: Double?
    private var basePitch: Double?
    nonisolated(unsafe) private var powerStateObserver: NSObjectProtocol?
    nonisolated(unsafe) private var reduceMotionObserver: NSObjectProtocol?

    public init() {
        powerStateObserver = NotificationCenter.default.addObserver(
            forName: .NSProcessInfoPowerStateDidChange,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in self?.reconcileMotionState() }
        }
        reduceMotionObserver = NotificationCenter.default.addObserver(
            forName: UIAccessibility.reduceMotionStatusDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in self?.reconcileMotionState() }
        }
    }

    deinit {
        if let o = powerStateObserver { NotificationCenter.default.removeObserver(o) }
        if let o = reduceMotionObserver { NotificationCenter.default.removeObserver(o) }
    }

    public var subscriberCount: Int { activeSubscribers.count }

    public func subscribe(token: UUID) {
        activeSubscribers.insert(token)
        reconcileMotionState()
    }

    public func unsubscribe(token: UUID) {
        activeSubscribers.remove(token)
        reconcileMotionState()
    }

    public func setAppActive(_ active: Bool) {
        isAppActive = active
        reconcileMotionState()
    }

    public func stopAllImmediately() {
        activeSubscribers.removeAll()
        stopMotionUpdates()
    }

    private func reconcileMotionState() {
        let shouldRun = !activeSubscribers.isEmpty
            && isAppActive
            && !ProcessInfo.processInfo.isLowPowerModeEnabled
            && !UIAccessibility.isReduceMotionEnabled
            && motionManager.isDeviceMotionAvailable

        if shouldRun {
            startMotionUpdatesIfNeeded()
        } else {
            stopMotionUpdates()
        }
    }

    private func startMotionUpdatesIfNeeded() {
        guard !isRunning else { return }
        baseRoll = nil
        basePitch = nil
        motionManager.deviceMotionUpdateInterval = 1.0 / 45.0 // 30–60Hz target window
        isRunning = true

        motionManager.startDeviceMotionUpdates(to: .main) { [weak self] motion, _ in
            guard let motion else { return }
            let roll = motion.attitude.roll
            let pitch = motion.attitude.pitch
            Task { @MainActor [weak self] in
                guard let self, self.isRunning else { return }
                if self.baseRoll == nil { self.baseRoll = roll }
                if self.basePitch == nil { self.basePitch = pitch }
                let deltaRollDeg = (roll - (self.baseRoll ?? roll)) * (180.0 / .pi)
                let deltaPitchDeg = (pitch - (self.basePitch ?? pitch)) * (180.0 / .pi)
                let clamp = BotAvatarMotionController.gyroClampDegrees
                self.rawYawDeg = max(-clamp, min(clamp, deltaRollDeg * 0.65))
                self.rawPitchDeg = max(-clamp, min(clamp, deltaPitchDeg * 0.65))
            }
        }
    }

    private func stopMotionUpdates() {
        if motionManager.isDeviceMotionActive {
            motionManager.stopDeviceMotionUpdates()
        }
        isRunning = false
        baseRoll = nil
        basePitch = nil
        rawYawDeg = 0
        rawPitchDeg = 0
    }
}
