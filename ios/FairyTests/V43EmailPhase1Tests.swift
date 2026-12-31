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
        mode: String? = nil,
        errorMessage: String? = nil
    ) -> ToolApprovalDTO {
        let zhBody = String(repeating: "这是一段用于测试中文邮件正文折行与展开全文按钮触发的真实业务审批内容。", count: 5)
        var uiMeta: [String: JSONValue]? = ["connector_icon": .string("envelope")]
        if let mode {
            uiMeta?["mode"] = .string(mode)
        }
        return ToolApprovalDTO(
            id: "apr-email-\(status.rawValue)",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "email:acc-gmail-1",
            serviceLabel: "alice@gmail.com",
            toolName: "email_send",
            humanTitle: "发送邮件",
            humanFields: [
                ToolApprovalFieldDTO(label: "from", value: "alice@gmail.com"),
                ToolApprovalFieldDTO(label: "to", value: "bob@example.com"),
                ToolApprovalFieldDTO(label: "cc", value: "cfo@example.com"),
                ToolApprovalFieldDTO(label: "subject", value: "[紧急] Q3 财报审批"),
                ToolApprovalFieldDTO(label: "body", value: zhBody, expandable: true),
                ToolApprovalFieldDTO(label: "attachments", value: "Q3-Deck.pdf (2.4 MB)"),
            ],
            riskLevel: .write,
            allowRememberForTurn: allowRememberForTurn,
            status: status,
            errorMessage: errorMessage,
            executionTarget: executionTarget,
            uiMeta: uiMeta,
            createdAt: Date()
        )
    }

    func testFairyToolLocalizerEmailTitlesFieldsAndPrimarySendCTA() {
        func makeToolApproval(_ toolName: String, mode: String? = nil) -> ToolApprovalDTO {
            ToolApprovalDTO(
                id: "apr-\(toolName)-\(mode ?? "default")",
                botID: "bot-1",
                messageID: "msg-1",
                sourceKey: "email:acc-gmail-1",
                serviceLabel: "alice@gmail.com",
                toolName: toolName,
                humanTitle: "",
                riskLevel: .write,
                status: .pending,
                uiMeta: mode.map { ["mode": .string($0)] }
            )
        }

        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send"), locale: "zh-Hans"), "发送邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send"), locale: "en"), "Send Email")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send", mode: "reply"), locale: "zh-Hans"), "回复邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send", mode: "reply"), locale: "en"), "Reply")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send", mode: "reply_all"), locale: "zh-Hans"), "全部回复")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send", mode: "reply_all"), locale: "en"), "Reply All")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send", mode: "forward"), locale: "zh-Hans"), "转发邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_send", mode: "forward"), locale: "en"), "Forward")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_list_folders"), locale: "en"), "List email folders")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_search"), locale: "zh-Hans"), "检索邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_read"), locale: "zh-Hans"), "阅读邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: makeToolApproval("email_download_attachment"), locale: "en"), "Download email attachment")

        XCTAssertEqual(FairyToolLocalizer.sourceBadge(for: makeToolApproval("email_send"), locale: "zh-Hans"), "邮箱")
        XCTAssertEqual(FairyToolLocalizer.sourceBadge(for: makeToolApproval("email_send"), locale: "en"), "Email")

        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "from", locale: "zh-Hans"), "发件箱")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "from", locale: "en"), "From")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "to", locale: "zh-Hans"), "收件人")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "to", locale: "en"), "To")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "subject", locale: "zh-Hans"), "主题")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "body_preview", locale: "en"), "Body")

        let pendingSend = makeEmailSendApproval(status: .pending, allowRememberForTurn: false)
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: pendingSend, locale: "zh-Hans"), "确认发送")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: pendingSend, locale: "en"), "Send")
    }

    func testEmailSendApprovalCardRendersPendingExecutingAndTerminalStates() {
        let statuses: [ToolApprovalStatus] = [.pending, .executing, .succeeded, .failed, .expired, .stopped, .canceled, .unknown("uncertain")]
        for status in statuses {
            let errMsg: String?
            if status == .failed {
                errMsg = "SMTP 535 Authentication failed: please update your app password in Connections settings"
            } else if case .unknown = status {
                errMsg = "Connection dropped after SMTP DATA; check your Sent folder before retrying."
            } else {
                errMsg = nil
            }
            let approval = makeEmailSendApproval(
                status: status,
                allowRememberForTurn: status == .pending ? nil : false,
                errorMessage: errMsg
            )
            if case .unknown = status {
                XCTAssertEqual(
                    ApprovalCardView.terminalReceiptDetail(for: approval, locale: "en"),
                    "Connection dropped after SMTP DATA; check your Sent folder before retrying."
                )
            }
            let view = ApprovalCardView(approval: approval, apiClient: nil) { _, _ in nil }
            let controller = UIHostingController(rootView: view)
            controller.view.frame = CGRect(x: 0, y: 0, width: 358, height: 480)
            controller.view.setNeedsLayout()
            controller.view.layoutIfNeeded()

            let fitting = controller.sizeThatFits(in: CGSize(width: 358, height: UIView.layoutFittingExpandedSize.height))
            XCTAssertGreaterThan(fitting.height, 16, "Expected non-zero layout height for status \(status.rawValue)")
            if status.isTerminal && status != .failed && status != .unknown("uncertain") {
                XCTAssertLessThan(fitting.height, 90, "Terminal receipt \(status.rawValue) should stay compact and frameless")
            }
            if status == .failed || status == .unknown("uncertain") {
                XCTAssertLessThan(fitting.height, 140, "Multi-line terminal receipt should wrap cleanly without card chrome")
            }
        }
    }

    func testEmailAccountFormSheetCreateAndEditModesLayoutCleanlyAndCascadeWarning() {
        let createSheet = EmailAccountFormSheet(
            title: FairyL10n.string("connections.email.add_title", locale: "en"),
            existing: nil,
            apiClient: nil,
            localeCode: "en",
            onSaved: {}
        )
        let createHost = UIHostingController(rootView: createSheet)
        let createSize = createHost.sizeThatFits(in: CGSize(width: 390, height: 760))
        XCTAssertGreaterThan(createSize.width, 300)
        XCTAssertGreaterThan(createSize.height, 200)

        let existing = EmailAccountDTO(
            id: "acc-qq-1",
            providerPreset: "qq",
            displayName: "demo@qq.com",
            emailAddress: "demo@qq.com",
            username: "demo@qq.com",
            imapHost: "imap.qq.com",
            imapPort: 993,
            imapTLSMode: .tls,
            sendEnabled: false,
            smtpHost: "",
            smtpPort: 0,
            smtpTLSMode: .tls,
            allowPrivateIP: false,
            isDefault: true,
            status: .needsReauth,
            lastError: "Invalid authorization code",
            automationCount: 3,
            createdAt: Date(),
            updatedAt: Date()
        )
        XCTAssertEqual(existing.primaryTitle, "demo@qq.com")
        XCTAssertNil(existing.secondarySubtitle)

        let deleteMsgWithRules = EmailAccountFormSheet.deleteConfirmationMessage(for: existing, locale: "zh-Hans")
        XCTAssertTrue(deleteMsgWithRules.contains("3"), "Cascade delete message must include automation count")
        let deleteMsgEn = EmailAccountFormSheet.deleteConfirmationMessage(for: existing, locale: "en")
        XCTAssertTrue(deleteMsgEn.contains("3"))
        XCTAssertFalse(FairyL10n.containsHan(deleteMsgEn))

        let noAutoAccount = EmailAccountDTO(id: "acc-2", emailAddress: "plain@gmail.com", automationCount: 0)
        let plainMsg = EmailAccountFormSheet.deleteConfirmationMessage(for: noAutoAccount, locale: "zh-Hans")
        XCTAssertFalse(plainMsg.contains("自动化规则"))

        let editSheet = EmailAccountFormSheet(
            title: FairyL10n.string("connections.email.edit_title", locale: "zh-Hans"),
            existing: existing,
            apiClient: nil,
            localeCode: "zh-Hans",
            onSaved: {},
            onDelete: { _ in }
        )
        let editHost = UIHostingController(rootView: editSheet)
        let editSize = editHost.sizeThatFits(in: CGSize(width: 390, height: 760))
        XCTAssertGreaterThan(editSize.width, 300)
        XCTAssertGreaterThan(editSize.height, 200)
    }

    func testEmailPresetInferenceManualEditGuardAndBilingualAuthHints() {
        let presets = EmailProviderPresetDTO.builtInFallbackPresets
        XCTAssertEqual(presets.count, 14)
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "alice@qq.com", from: presets)?.presetID, "qq")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "bob@163.com", from: presets)?.presetID, "netease_163")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "carol@yeah.net", from: presets)?.presetID, "netease_yeah")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "ceo@gmail.com", from: presets)?.presetID, "gmail")
        XCTAssertEqual(EmailProviderPresetDTO.inferPreset(forEmail: "ops@icloud.com", from: presets)?.presetID, "icloud")
        XCTAssertNil(EmailProviderPresetDTO.inferPreset(forEmail: "dev@custom-corp.io", from: presets))

        let gmailPreset = presets.first(where: { $0.presetID == "gmail" })!
        var guardState = EmailFormPresetGuard(
            isEditingExisting: false,
            initialPresetID: gmailPreset.presetID,
            initialSnapshot: .init(preset: gmailPreset)
        )
        // R2-P1-3 async .onChange simulation: foo@qq.com -> delayed .onChange -> foo@163.com still auto-switches
        let qqInferred = guardState.inferredPresetOnEmailChange(email: "foo@qq.com", currentPresetID: "gmail", from: presets)
        XCTAssertEqual(qqInferred?.presetID, "qq")
        let qqSnap = EmailFormPresetGuard.ServerSnapshot(preset: qqInferred!)
        guardState.recordProgrammaticPresetApply(presetID: "qq", snapshot: qqSnap)
        XCTAssertFalse(guardState.handlePresetSelectionChange(newPresetID: "qq"))
        XCTAssertFalse(guardState.handleServerFieldChange(current: qqSnap))

        let neteaseInferred = guardState.inferredPresetOnEmailChange(email: "foo@163.com", currentPresetID: "qq", from: presets)
        XCTAssertEqual(neteaseInferred?.presetID, "netease_163")

        var customSnap = qqSnap
        customSnap.imapHost = "imap.internal.corp"
        XCTAssertTrue(guardState.handleServerFieldChange(current: customSnap))
        XCTAssertNil(guardState.inferredPresetOnEmailChange(email: "alice@gmail.com", currentPresetID: "qq", from: presets))

        // R2-P1-4 & R2-P2-6: iOS ConnectionsSheet enable/disable toggle contract & light-text Read-only subtitle
        XCTAssertEqual(ConnectionsSheet.emailToggleUpdateRequest(enabled: false).status, .disabled)
        XCTAssertEqual(ConnectionsSheet.emailToggleUpdateRequest(enabled: true).status, .connected)

        let roActive = EmailAccountDTO(
            id: "acc-ro-1",
            displayName: "账单收件箱",
            emailAddress: "alerts@yeah.net",
            sendEnabled: false,
            status: .connected
        )
        XCTAssertEqual(ConnectionsSheet.emailAccountSubtitle(roActive, locale: "zh-Hans"), "alerts@yeah.net · 仅读取")
        XCTAssertEqual(ConnectionsSheet.emailAccountSubtitle(roActive, locale: "en"), "alerts@yeah.net · Read-only")

        let roDisabled = EmailAccountDTO(
            id: "acc-ro-2",
            displayName: "账单收件箱",
            emailAddress: "alerts@yeah.net",
            sendEnabled: false,
            status: .disabled
        )
        XCTAssertFalse(ConnectionsSheet.emailAccountSubtitle(roDisabled, locale: "zh-Hans").contains("仅读取"))
        XCTAssertTrue(ConnectionsSheet.emailAccountSubtitle(roDisabled, locale: "zh-Hans").contains("已停用"))

        for preset in presets {
            XCTAssertFalse(FairyL10n.containsHan(preset.localizedName(locale: "en")), "EN preset name leaked Han: \(preset.presetID)")
            XCTAssertFalse(FairyL10n.containsHan(preset.authHint(locale: "en")), "EN auth hint leaked Han: \(preset.presetID)")
        }
        let qqPreset = presets.first(where: { $0.presetID == "qq" })
        XCTAssertEqual(qqPreset?.localizedName(locale: "zh-Hans"), "QQ 邮箱")
        XCTAssertEqual(qqPreset?.localizedName(locale: "en"), "QQ Mail")
        XCTAssertTrue(qqPreset?.authHint(locale: "zh-Hans").contains("授权码") == true)
        XCTAssertTrue(qqPreset?.authHint(locale: "en").lowercased().contains("authorization") == true)
    }
}
