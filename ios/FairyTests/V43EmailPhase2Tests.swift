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
}
