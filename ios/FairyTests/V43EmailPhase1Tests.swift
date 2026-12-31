import FairyCore
import SwiftUI
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class V43EmailPhase1Tests: XCTestCase {
    private func makeEmailSendApproval(
        status: ToolApprovalStatus = .pending,
        allowRememberForTurn: Bool? = false,
        executionTarget: String? = "server",
        errorMessage: String? = nil
    ) -> ToolApprovalDTO {
        let longBody = (1...8).map { "Line \($0): Q3 board update summary and next action items for review." }.joined(separator: "\n")
        return ToolApprovalDTO(
            id: "apr-email-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "email:acc-gmail-1",
            serviceLabel: "Work Gmail",
            toolName: "email_send",
            humanTitle: "Send email via Work Gmail",
            humanFields: [
                ToolApprovalFieldDTO(label: "to", value: "alice@example.com, bob@example.com"),
                ToolApprovalFieldDTO(label: "cc", value: "cfo@example.com"),
                ToolApprovalFieldDTO(label: "subject", value: "Q3 Board Deck Ready for Review"),
                ToolApprovalFieldDTO(label: "attachments", value: "Q3-Deck.pdf (2.4 MB)"),
                ToolApprovalFieldDTO(label: "body", value: longBody, expandable: true),
            ],
            riskLevel: .write,
            allowRememberForTurn: allowRememberForTurn,
            status: status,
            errorMessage: errorMessage,
            executionTarget: executionTarget,
            createdAt: Date()
        )
    }

    func testFairyToolLocalizerEmailTitlesFieldsAndPrimarySendCTA() {
        func makeToolApproval(_ toolName: String) -> ToolApprovalDTO {
            ToolApprovalDTO(
                id: "apr-\(toolName)",
                botID: "bot-1",
                messageID: "msg-1",
                sourceKey: "email:acc-gmail-1",
                serviceLabel: "Work Gmail",
                toolName: toolName,
                humanTitle: "",
                riskLevel: .write,
                status: .pending
            )
        }

        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send"), locale: "zh-Hans"), "发送邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send"), locale: "en"), "Send email")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_list_folders"), locale: "en"), "List email folders")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_search"), locale: "zh-Hans"), "检索邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_read"), locale: "zh-Hans"), "阅读邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_download_attachment"), locale: "en"), "Download email attachment")

        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "to", locale: "zh-Hans"), "收件人")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "to", locale: "en"), "To")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "subject", locale: "zh-Hans"), "主题")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "body", locale: "en"), "Body")

        let pendingSend = makeEmailSendApproval(status: .pending, allowRememberForTurn: false)
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: pendingSend, locale: "zh-Hans"), "确认发送")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: pendingSend, locale: "en"), "Send")
    }

    func testEmailSendApprovalCardRendersPendingAndTerminalFramelessStates() {
        for status in [ToolApprovalStatus.pending, .succeeded, .failed, .expired, .stopped, .canceled] {
            let approval = makeEmailSendApproval(
                status: status,
                allowRememberForTurn: false,
                errorMessage: status == .failed ? "SMTP authentication failed" : nil
            )
            let view = ApprovalCardView(approval: approval, apiClient: nil) { _, _ in nil }
            let controller = UIHostingController(rootView: view)
            controller.view.frame = CGRect(x: 0, y: 0, width: 358, height: 420)
            controller.view.setNeedsLayout()
            controller.view.layoutIfNeeded()

            let fitting = controller.sizeThatFits(in: CGSize(width: 358, height: UIView.layoutFittingExpandedSize.height))
            XCTAssertGreaterThan(fitting.height, 16, "Expected non-zero layout height for status \(status.rawValue)")
            if status.isTerminal {
                XCTAssertLessThan(fitting.height, 110, "Terminal receipt \(status.rawValue) should stay compact and frameless")
            }
        }
    }

    func testEmailAccountFormSheetCreateAndEditModesLayoutCleanly() {
        let createSheet = EmailAccountFormSheet(
            title: FairyL10n.string("connections.email.add_title", locale: "en"),
            existing: nil,
            apiClient: nil,
            localeCode: "en",
            onSaved: {}
        )
        let createHost = UIHostingController(rootView: createSheet)
        createHost.view.frame = CGRect(x: 0, y: 0, width: 390, height: 760)
        createHost.view.setNeedsLayout()
        createHost.view.layoutIfNeeded()
        XCTAssertGreaterThan(createHost.view.bounds.height, 0)

        let existing = EmailAccountDTO(
            id: "acc-qq-1",
            providerPreset: "qq",
            displayName: "Personal QQ",
            emailAddress: "demo@qq.com",
            username: "demo@qq.com",
            imapHost: "imap.qq.com",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.qq.com",
            smtpPort: 465,
            smtpTLSMode: .tls,
            allowPrivateIP: false,
            isDefault: true,
            status: .needsReauth,
            lastError: "Invalid authorization code",
            createdAt: Date(),
            updatedAt: Date()
        )
        let editSheet = EmailAccountFormSheet(
            title: FairyL10n.string("connections.email.edit_title", locale: "zh-Hans"),
            existing: existing,
            apiClient: nil,
            localeCode: "zh-Hans",
            onSaved: {}
        )
        let editHost = UIHostingController(rootView: editSheet)
        editHost.view.frame = CGRect(x: 0, y: 0, width: 390, height: 760)
        editHost.view.setNeedsLayout()
        editHost.view.layoutIfNeeded()
        XCTAssertGreaterThan(editHost.view.bounds.height, 0)
    }

    func testEmailPresetInferenceAndBilingualAuthHints() {
        let presets = EmailProviderPresetDTO.builtInFallbackPresets
        XCTAssertEqual(presets.count, 8)
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "alice@qq.com", from: presets)?.presetID, "qq")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "bob@163.com", from: presets)?.presetID, "netease_163")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "ceo@gmail.com", from: presets)?.presetID, "gmail")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "ops@icloud.com", from: presets)?.presetID, "icloud")
        XCTAssertNil(EmailProviderPresetDTO.inferPreset(forEmail: "dev@custom-corp.io", from: presets))

        let qqPreset = presets.first(where: { $0.presetID == "qq" })
        XCTAssertTrue(qqPreset?.authHint(locale: "zh-Hans").contains("授权码") == true)
        XCTAssertTrue(qqPreset?.authHint(locale: "en").lowercased().contains("authorization") == true)
    }
}
