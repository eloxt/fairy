import FairyCore
import UIKit
import UserNotifications

/// UIApplicationDelegate managing orientation locks and completion-handler `UNUserNotificationCenterDelegate`
/// routing (strictly obeying INV-10: completion-handler overloads + `DispatchQueue.main.async` main-thread hop).
/// Buffers cold-launch deep links, push tokens, and quick-approval actions until `AppSessionController` attaches.
public final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    public typealias QuickApprovalHandler = (
        _ approvalID: String,
        _ approve: Bool,
        _ botID: String?,
        _ completion: @escaping @Sendable () -> Void
    ) -> Void

    @MainActor public static var onDeepLinkRoute: ((DeepLinkRoute) -> Void)?
    @MainActor public static var onPushTokenRegistered: ((String) -> Void)?
    @MainActor public static var onQuickApprovalAction: QuickApprovalHandler?

    @MainActor public static var pendingDeepLinkRoute: DeepLinkRoute?
    @MainActor public static var pendingPushToken: String?
    @MainActor public static var pendingQuickApprovals: [(approvalID: String, approve: Bool, botID: String?, completion: @Sendable () -> Void)] = []

    public nonisolated static let approvalCategoryIdentifier = "FAIRY_APPROVAL"
    public nonisolated static let approveActionIdentifier = "APPROVE_ACTION"
    public nonisolated static let cancelActionIdentifier = "CANCEL_ACTION"

    public func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        let center = UNUserNotificationCenter.current()
        center.delegate = self
        registerNotificationCategories(center: center)
        return true
    }

    public func application(
        _ application: UIApplication,
        supportedInterfaceOrientationsFor window: UIWindow?
    ) -> UIInterfaceOrientationMask {
        OrientationLock.supportedOrientations(for: window)
    }

    public func application(
        _ application: UIApplication,
        didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data
    ) {
        let hexToken = deviceToken.map { String(format: "%02x", $0) }.joined()
        DispatchQueue.main.async {
            if let handler = Self.onPushTokenRegistered {
                handler(hexToken)
            } else {
                Self.pendingPushToken = hexToken
            }
        }
    }

    public func application(
        _ application: UIApplication,
        didFailToRegisterForRemoteNotificationsWithError error: Error
    ) {
        // Gracefully ignore in Simulator / offline environments without throwing.
    }

    // MARK: - UNUserNotificationCenterDelegate (Completion-Handler Overloads per INV-10)

    public nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        completionHandler([.banner, .sound, .badge])
    }

    public nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let actionID = response.actionIdentifier
        let userInfo = response.notification.request.content.userInfo
        let payload = Self.parsePayload(from: userInfo)
        nonisolated(unsafe) let finish = completionHandler

        if actionID == Self.approveActionIdentifier || actionID == Self.cancelActionIdentifier,
           let approvalID = payload?.approvalID, !approvalID.isEmpty {
            let approve = (actionID == Self.approveActionIdentifier)
            let botID = payload?.botID
            let wrappedFinish: @Sendable () -> Void = {
                DispatchQueue.main.async { finish() }
            }
            DispatchQueue.main.async {
                if let handler = Self.onQuickApprovalAction {
                    handler(approvalID, approve, botID, wrappedFinish)
                } else {
                    Self.pendingQuickApprovals.append((approvalID, approve, botID, wrappedFinish))
                }
            }
            return
        }

        if let payload {
            let route = DeepLinkRouter.route(pushPayload: payload)
            DispatchQueue.main.async {
                if let handler = Self.onDeepLinkRoute {
                    handler(route)
                } else {
                    Self.pendingDeepLinkRoute = route
                }
            }
        }
        DispatchQueue.main.async {
            finish()
        }
    }

    // MARK: - Helpers

    private func registerNotificationCategories(center: UNUserNotificationCenter) {
        let approveAction = UNNotificationAction(
            identifier: Self.approveActionIdentifier,
            title: "允许",
            options: [.authenticationRequired]
        )
        let cancelAction = UNNotificationAction(
            identifier: Self.cancelActionIdentifier,
            title: "取消",
            options: [.destructive, .authenticationRequired]
        )
        let approvalCategory = UNNotificationCategory(
            identifier: Self.approvalCategoryIdentifier,
            actions: [approveAction, cancelAction],
            intentIdentifiers: [],
            options: []
        )
        center.setNotificationCategories([approvalCategory])
    }

    private nonisolated static func parsePayload(from userInfo: [AnyHashable: Any]) -> FairyPushPayload? {
        guard JSONSerialization.isValidJSONObject(userInfo),
              let data = try? JSONSerialization.data(withJSONObject: userInfo, options: []) else {
            return nil
        }
        return FairyPushPayload.parse(apnsJSONData: data)
    }
}

/// Nonisolated TCC permission request helpers (strictly obeying INV-8: `@Sendable` callbacks, never `@MainActor` isolated).
public enum FairyPermissionHelper {
    public nonisolated static func requestNotificationAuthorization(
        completion: @escaping @Sendable (Bool) -> Void
    ) {
        UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge]) { granted, _ in
            completion(granted)
        }
    }

    public nonisolated static func checkNotificationAuthorizationStatus(
        completion: @escaping @Sendable (UNAuthorizationStatus) -> Void
    ) {
        UNUserNotificationCenter.current().getNotificationSettings { settings in
            completion(settings.authorizationStatus)
        }
    }
}
