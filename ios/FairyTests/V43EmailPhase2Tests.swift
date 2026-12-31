import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class V43EmailPhase2Tests: XCTestCase {
    func testEmailAutomationDetailDraftDirtyAndMultiDelimiterDeduplication() {
        let auto = EmailAutomationDTO(
            id: "auto-ios-1",
            botID: "bot-1",
            accountID: "acc-1",
            accountEmail: "alice@gmail.com",
            title: "VIP Alerts",
            folder: "INBOX",
            fromFilters: ["@vip.com"],
            subjectContains: ["Invoice"],
            conditionPrompt: "Urgent payment request",
            instruction: "Summarize amount and due date",
            silentIfNoChange: false,
            status: .paused,
            pauseReason: .unreadSpendGuard,
            unreadStreak: 3,
            lastTriggeredAt: Date(timeIntervalSince1970: 1_767_168_000)
        )

        var draft = EmailAutomationDetailDraft(automation: auto)
        let initial = draft
        XCTAssertTrue(draft.isValid)
        XCTAssertEqual(draft, initial)

        draft.fromFiltersText = " @vip.com，ceo@acme.io;\n@VIP.COM；billing@acme.io "
        draft.subjectContainsText = "Invoice, Receipt；账单\ninvoice"
        draft.folder = "   "
        XCTAssertNotEqual(draft, initial)

        let req = draft.toUpdateRequest()
        XCTAssertEqual(req.folder, "INBOX")
        XCTAssertEqual(req.fromFilters, ["@vip.com", "ceo@acme.io", "billing@acme.io"])
        XCTAssertEqual(req.subjectContains, ["Invoice", "Receipt", "账单"])

        draft.instruction = "   "
        XCTAssertFalse(draft.isValid)
    }

    func testPauseReasonUserPausedAndLegacyManualDecodingAndLocalizedCopy() {
        XCTAssertEqual(EmailAutomationPauseReason(wireValue: "user_paused"), .userPaused)
        XCTAssertEqual(EmailAutomationPauseReason(wireValue: "manual"), .userPaused)
        XCTAssertEqual(EmailAutomationPauseReason.userPaused.rawValue, "user_paused")

        let createdEvt = MessageDTO(
            id: "m-ios-1",
            botID: "bot-1",
            userID: "u-1",
            role: .systemEvent,
            content: "",
            status: .completed,
            systemEvent: SystemEventDTO(
                type: .emailAutomationChanged,
                action: .created,
                automationID: "auto-ios-1",
                title: "VIP Alerts"
            )
        )
        XCTAssertEqual(SystemEventFormatter.systemImageName(for: createdEvt), "envelope")
        XCTAssertEqual(
            SystemEventFormatter.displayText(for: createdEvt, locale: "zh-Hans"),
            "已创建邮件触发「VIP Alerts」"
        )
        XCTAssertEqual(
            SystemEventFormatter.displayText(for: createdEvt, locale: "en"),
            "Created email trigger \"VIP Alerts\""
        )
    }

    @MainActor
    func testEmailAutomationDetailSheetErrorCallbackContract() async {
        let auto = EmailAutomationDTO(
            id: "auto-ios-err",
            botID: "bot-1",
            accountID: "acc-1",
            accountEmail: "alice@gmail.com",
            title: "Account Guard",
            instruction: "Notify",
            status: .paused,
            pauseReason: .accountError
        )
        let sheet = EmailAutomationDetailSheet(
            automation: auto,
            localeCode: "en",
            onSave: { _ in "Failed to save" },
            onResume: { "Linked email account is not connected (email_account_not_connected)." },
            onDelete: { nil },
            onOpenConnections: {}
        )
        let resumeErr = await sheet.onResume()
        XCTAssertNotNil(resumeErr)
        XCTAssertTrue(resumeErr?.contains("email_account_not_connected") == true)
        let saveErr = await sheet.onSave(EmailAutomationDetailDraft(automation: auto).toUpdateRequest())
        XCTAssertEqual(saveErr, "Failed to save")
        let deleteErr = await sheet.onDelete()
        XCTAssertNil(deleteErr)
    }

    func testEmailAutomationSheetTransitionStateSequentialOpenConnectionsAndNormalDismiss() {
        let auto = EmailAutomationDTO(
            id: "auto-ios-transition",
            botID: "bot-1",
            accountID: "acc-1",
            accountEmail: "alice@gmail.com",
            title: "Account Guard",
            instruction: "Notify",
            status: .paused,
            pauseReason: .accountError
        )

        // 1. Open editor -> request open connections -> verify same-tick presentation is suppressed until onDismiss.
        var state = EmailAutomationSheetTransitionState()
        state.presentEditor(auto)
        XCTAssertEqual(state.editingEmailAutomation?.id, auto.id)
        XCTAssertFalse(state.pendingOpenConnections)
        XCTAssertFalse(state.showConnectionsSheet)

        state.requestOpenConnections()
        XCTAssertNil(state.editingEmailAutomation)
        XCTAssertTrue(state.pendingOpenConnections)
        XCTAssertFalse(state.showConnectionsSheet, "ConnectionsSheet must not be presented on the same tick as editor dismissal")

        state.handleEditorDismissed()
        XCTAssertFalse(state.pendingOpenConnections)
        XCTAssertTrue(state.showConnectionsSheet, "ConnectionsSheet must present once editor onDismiss completes")

        // 2. Subsequent normal dismiss of editor must keep ConnectionsSheet closed.
        state.showConnectionsSheet = false
        state.presentEditor(auto)
        XCTAssertEqual(state.editingEmailAutomation?.id, auto.id)
        state.editingEmailAutomation = nil
        state.handleEditorDismissed()
        XCTAssertFalse(state.pendingOpenConnections)
        XCTAssertFalse(state.showConnectionsSheet, "Normal editor dismissal must not present ConnectionsSheet")
    }

    func testEmailAutomationDetailSheetFormattedLastTriggeredFollowsInAppLocale() {
        XCTAssertEqual(
            EmailAutomationDetailSheet.formattedLastTriggered(nil, localeCode: "zh-Hans"),
            FairyL10n.string("email_automations.last_triggered_never", locale: "zh-Hans")
        )
        XCTAssertEqual(
            EmailAutomationDetailSheet.formattedLastTriggered(nil, localeCode: "en"),
            FairyL10n.string("email_automations.last_triggered_never", locale: "en")
        )

        // 2025-12-15T12:00:00Z -> Dec 15, 2025 across all practical time zones (UTC-11 through UTC+11).
        let sampleDate = Date(timeIntervalSince1970: 1_765_800_000)
        let zhText = EmailAutomationDetailSheet.formattedLastTriggered(sampleDate, localeCode: "zh-Hans")
        let enText = EmailAutomationDetailSheet.formattedLastTriggered(sampleDate, localeCode: "en")

        XCTAssertTrue(zhText.contains("年") && zhText.contains("月") && zhText.contains("日"), "Expected Chinese date markers in: \(zhText)")
        XCTAssertTrue(enText.contains("2025"), "Expected English year in: \(enText)")
        XCTAssertFalse(enText.contains("年"), "English date must not leak Han date markers: \(enText)")
        XCTAssertNotEqual(zhText, enText)
    }
}
