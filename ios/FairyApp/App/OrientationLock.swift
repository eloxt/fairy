import UIKit

/// Controls interface orientation locking across Fairy iOS:
/// - Default on iPhone: `.portrait`
/// - Temporary unlock/rotation to `.landscape` while `TableFullscreenViewer` is presented,
///   automatically restoring `.portrait` upon dismissal.
/// - iPad remains free to rotate in all orientations.
@MainActor
public enum OrientationLock {
    public static let defaultPhoneMask: UIInterfaceOrientationMask = .portrait
    public private(set) static var currentMask: UIInterfaceOrientationMask = defaultPhoneMask

    public static func supportedOrientations(for window: UIWindow?) -> UIInterfaceOrientationMask {
        if UIDevice.current.userInterfaceIdiom == .pad {
            return .all
        }
        return currentMask
    }

    public static func setAllowedMask(_ mask: UIInterfaceOrientationMask, requestRotation: Bool = false) {
        currentMask = mask
        guard UIDevice.current.userInterfaceIdiom == .phone else { return }

        for scene in UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }) {
            notifyControllers(in: scene)
            if requestRotation {
                scene.requestGeometryUpdate(.iOS(interfaceOrientations: mask)) { _ in }
            }
        }
    }

    public static func enterFullscreenLandscape() {
        setAllowedMask([.landscapeLeft, .landscapeRight], requestRotation: true)
    }

    public static func restoreDefaultPortrait() {
        setAllowedMask(defaultPhoneMask, requestRotation: true)
    }

    private static func notifyControllers(in scene: UIWindowScene) {
        for window in scene.windows {
            var current = window.rootViewController
            while let controller = current {
                controller.setNeedsUpdateOfSupportedInterfaceOrientations()
                current = controller.presentedViewController
            }
        }
    }
}
