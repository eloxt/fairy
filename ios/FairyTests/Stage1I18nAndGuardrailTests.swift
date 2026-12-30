import FairyCore
import Foundation
import UIKit
import UserNotifications
import XCTest
@testable import Fairy

private actor Stage1MockTransport: HTTPTransport {
    typealias Handler = @Sendable (HTTPRequest) async throws -> HTTPResponse
    private let handler: Handler
    private var requests: [HTTPRequest] = []

    init(handler: @escaping Handler) {
        self.handler = handler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        requests.append(request)
        return try await handler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        try await send(request)
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        throw FairyAPIError.transportError("unused")
    }

    func allRequests() -> [HTTPRequest] { requests }
}

private final class RecordedLocalesBox: @unchecked Sendable {
    private let lock = NSLock()
    private var values: [String] = []

    func append(_ value: String) {
        lock.lock()
        values.append(value)
        lock.unlock()
    }

    var all: [String] {
        lock.lock()
        defer { lock.unlock() }
        return values
    }
}

@MainActor
final class Stage1I18nAndGuardrailTests: XCTestCase {
    private func makeIsolatedDefaults() -> (UserDefaults, String) {
        let suite = "com.fairy.app.stage1.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        return (defaults, suite)
    }

    func testDefaultServerURLIsEloxtProductionDomain() {
        XCTAssertEqual(AppSessionController.defaultServerURLString, "https://fairy.eloxt.cn")
    }

    func testAppDelegateNotificationCategoriesLocalizeAllowAndCancel() {
        let zhCategories = AppDelegate.buildNotificationCategories(locale: "zh-CN")
        let zhCategory = zhCategories.first { $0.identifier == AppDelegate.approvalCategoryIdentifier }
        XCTAssertNotNil(zhCategory)
        XCTAssertEqual(
            zhCategory?.actions.first { $0.identifier == AppDelegate.approveActionIdentifier }?.title,
            "允许"
        )
        XCTAssertEqual(
            zhCategory?.actions.first { $0.identifier == AppDelegate.cancelActionIdentifier }?.title,
            "取消"
        )

        let enCategories = AppDelegate.buildNotificationCategories(locale: "en")
        let enCategory = enCategories.first { $0.identifier == AppDelegate.approvalCategoryIdentifier }
        XCTAssertNotNil(enCategory)
        XCTAssertEqual(
            enCategory?.actions.first { $0.identifier == AppDelegate.approveActionIdentifier }?.title,
            "Allow"
        )
        XCTAssertEqual(
            enCategory?.actions.first { $0.identifier == AppDelegate.cancelActionIdentifier }?.title,
            "Cancel"
        )
    }

    func testSetUILanguageHotUpdatesCategoriesNotificationAndPushTokenLocale() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let langStore = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["zh-Hans-CN"] })
        langStore.preference = .zhCN

        let creds = AuthCredentials(
            accessToken: "tok_stage1",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "ref_stage1",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "usr_1"
        )
        let bootstrapJSON = """
        {
          "ok": true,
          "data": {
            "user": {
              "id": "usr_1",
              "email": "u@example.com",
              "nickname": "U",
              "role": "user",
              "status": "active",
              "token_version": 1,
              "created_at": "2026-12-30T00:00:00Z",
              "updated_at": "2026-12-30T00:00:00Z"
            },
            "bots": [],
            "bot_sections": [],
            "change_seq": 1,
            "server_time": "2026-12-30T00:00:00Z"
          }
        }
        """
        let pushOKJSON = #"{"ok":true,"data":{"ok":true,"quiet_hours_enabled":false,"quiet_start_hour":23,"quiet_end_hour":8,"locale":"en"}}"#

        let transport = Stage1MockTransport { req in
            if req.url.path == "/v1/sync/bootstrap" {
                return HTTPResponse(statusCode: 200, body: Data(bootstrapJSON.utf8))
            }
            if req.url.path == "/v1/devices/push-token" {
                return HTTPResponse(statusCode: 200, body: Data(pushOKJSON.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"ok":true}}"#.utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(initial: creds),
            defaults: defaults,
            languageStore: langStore,
            transport: transport,
            bindAppDelegateHooks: false
        )

        let recordedCategories = RecordedLocalesBox()
        session.notificationCategoryRegistrar = { locale in
            recordedCategories.append(locale)
        }

        let notificationExpectation = expectation(description: "fairyUILanguageDidChange posted")
        let observedNotifLocales = RecordedLocalesBox()
        let observer = NotificationCenter.default.addObserver(
            forName: .fairyUILanguageDidChange,
            object: session,
            queue: .main
        ) { notif in
            if let apiLocale = notif.userInfo?["apiLocale"] as? String {
                observedNotifLocales.append(apiLocale)
            }
            notificationExpectation.fulfill()
        }
        defer { NotificationCenter.default.removeObserver(observer) }

        // Authenticate and register an APNs push token first
        await session.restoreSessionIfPossible()
        XCTAssertTrue(session.isAuthenticated)
        await session.handleRegisteredPushToken("aabbccddeeff")

        // Hot-switch language to English (zero restart)
        session.setUILanguage(.en)
        await fulfillment(of: [notificationExpectation], timeout: 2.0)

        XCTAssertEqual(session.uiLanguage, .en)
        XCTAssertEqual(session.resolvedAPILocale, "en")
        XCTAssertEqual(session.effectiveLocale.identifier, "en")
        XCTAssertEqual(observedNotifLocales.all, ["en"])
        XCTAssertEqual(recordedCategories.all, ["en"])

        // Wait for silent push-token locale re-sync
        for _ in 0..<30 {
            let pushReqs = await transport.allRequests().filter { $0.url.path == "/v1/devices/push-token" }
            if pushReqs.count >= 2 { break }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }

        let pushReqs = await transport.allRequests().filter { $0.url.path == "/v1/devices/push-token" }
        XCTAssertGreaterThanOrEqual(pushReqs.count, 2, "Switching language must silently re-sync push token locale")
        if let lastPush = pushReqs.last, let body = lastPush.body,
           let json = try JSONSerialization.jsonObject(with: body) as? [String: Any] {
            XCTAssertEqual(json["locale"] as? String, "en")
            XCTAssertEqual(lastPush.headers[FairyAPIClient.acceptLanguageHeader], "en")
        } else {
            XCTFail("Missing push token request body")
        }

        // Clean up background sync stream
        session.handleBackgroundTransition()
    }

    func testChatTimelineHelperCachesFormattersPerLocaleAndSwitchesCleanly() {
        ChatTimelineHelper.invalidateCachedFormatters()
        let baseRebuilds = ChatTimelineHelper.cachedFormatterRebuildCount

        var comps = DateComponents()
        comps.year = 2026
        comps.month = 12
        comps.day = 30
        comps.hour = 14
        comps.minute = 30
        let now = Calendar.current.date(from: comps)!
        let yesterday = Calendar.current.date(byAdding: .day, value: -1, to: now)!

        // Repeated calls in zh-CN only build the formatter bundle ONCE (PM-465)
        let zh1 = ChatTimelineHelper.formattedTimestamp(yesterday, now: now, locale: "zh-CN")
        let zh2 = ChatTimelineHelper.formattedTimestamp(yesterday, now: now, locale: "zh-CN")
        XCTAssertEqual(zh1, "昨天 14:30")
        XCTAssertEqual(zh2, "昨天 14:30")
        XCTAssertEqual(ChatTimelineHelper.cachedFormatterRebuildCount, baseRebuilds + 1)

        // Switching locale to en rebuilds once and formats Yesterday
        let en1 = ChatTimelineHelper.formattedTimestamp(yesterday, now: now, locale: "en")
        let en2 = ChatTimelineHelper.formattedTimestamp(yesterday, now: now, locale: "en")
        XCTAssertEqual(en1, "Yesterday 14:30")
        XCTAssertEqual(en2, "Yesterday 14:30")
        XCTAssertEqual(ChatTimelineHelper.cachedFormatterRebuildCount, baseRebuilds + 2)
    }

    func testWindowAppearancePreferenceMapsUIUserInterfaceStyleWithoutPreferredColorScheme() {
        XCTAssertEqual(FairyAppearancePreference.system.userInterfaceStyle, .unspecified)
        XCTAssertEqual(FairyAppearancePreference.light.userInterfaceStyle, .light)
        XCTAssertEqual(FairyAppearancePreference.dark.userInterfaceStyle, .dark)

        XCTAssertEqual(FairyAppearancePreference.system.displayTitle(locale: "zh-CN"), "跟随系统")
        XCTAssertEqual(FairyAppearancePreference.system.displayTitle(locale: "en"), "System")
        XCTAssertEqual(FairyAppearancePreference.light.displayTitle(locale: "en"), "Light")
        XCTAssertEqual(FairyAppearancePreference.dark.displayTitle(locale: "en"), "Dark")

        let testWindow = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        WindowAppearanceController.apply(.dark, to: testWindow)
        XCTAssertEqual(testWindow.overrideUserInterfaceStyle, .dark)
        WindowAppearanceController.apply(.system, to: testWindow)
        XCTAssertEqual(testWindow.overrideUserInterfaceStyle, .unspecified)
    }

    func testHoldToTalkOverlayI2FixedWidthAndConciseBilingualLabels() {
        XCTAssertEqual(HoldToTalkOverlayView.targetColumnWidth, 112)

        XCTAssertEqual(HoldToTalkOverlayView.cancelLabel(isArmed: false, locale: "en"), "Cancel")
        XCTAssertEqual(HoldToTalkOverlayView.cancelLabel(isArmed: true, locale: "en"), "Release")
        XCTAssertEqual(HoldToTalkOverlayView.editTextLabel(isArmed: false, locale: "en"), "To Text")
        XCTAssertEqual(HoldToTalkOverlayView.editTextLabel(isArmed: true, locale: "en"), "Edit Text")
        XCTAssertEqual(HoldToTalkOverlayView.bottomHint(for: .send, locale: "en"), "Release to Send")
        XCTAssertEqual(HoldToTalkOverlayView.bottomHint(for: .cancel, locale: "en"), "Release to Cancel")
        XCTAssertEqual(HoldToTalkOverlayView.bottomHint(for: .editText, locale: "en"), "Release to Edit")

        XCTAssertEqual(HoldToTalkOverlayView.cancelLabel(isArmed: false, locale: "zh-CN"), "取消")
        XCTAssertEqual(HoldToTalkOverlayView.cancelLabel(isArmed: true, locale: "zh-CN"), "松开取消")
        XCTAssertEqual(HoldToTalkOverlayView.editTextLabel(isArmed: false, locale: "zh-CN"), "转文字")
        XCTAssertEqual(HoldToTalkOverlayView.editTextLabel(isArmed: true, locale: "zh-CN"), "转文字编辑")

        for text in [
            HoldToTalkOverlayView.cancelLabel(isArmed: false, locale: "en"),
            HoldToTalkOverlayView.cancelLabel(isArmed: true, locale: "en"),
            HoldToTalkOverlayView.editTextLabel(isArmed: false, locale: "en"),
            HoldToTalkOverlayView.editTextLabel(isArmed: true, locale: "en"),
            HoldToTalkOverlayView.bottomHint(for: .send, locale: "en"),
            HoldToTalkOverlayView.bottomHint(for: .cancel, locale: "en"),
            HoldToTalkOverlayView.bottomHint(for: .editText, locale: "en"),
        ] {
            XCTAssertFalse(FairyL10n.containsHan(text), "Han character leaked in HoldToTalk EN label: \(text)")
        }
    }
}
