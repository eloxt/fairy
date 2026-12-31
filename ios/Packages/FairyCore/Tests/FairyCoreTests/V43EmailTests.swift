import Foundation
import XCTest
@testable import FairyCore

final class V43EmailTests: XCTestCase {
    func testConnectionsOverviewDecodesEmailAccountsAndDefaultsEmpty() throws {
        let withEmailJSON = """
        {
          "oauth_connectors": [],
          "shared_mcp_servers": [],
          "personal_mcp_servers": [],
          "personal_policy": {
            "allow_personal_mcp": true,
            "max_per_user": 10
          },
          "email_accounts": [
            {
              "id": "acct-1",
              "provider_preset": "gmail",
              "display_name": "Alice Gmail",
              "email_address": "alice@gmail.com",
              "username": "alice@gmail.com",
              "imap_host": "imap.gmail.com",
              "imap_port": 993,
              "imap_tls_mode": "tls",
              "smtp_host": "smtp.gmail.com",
              "smtp_port": 465,
              "smtp_tls_mode": "tls",
              "allow_private_ip": false,
              "is_default": true,
              "status": "connected",
              "consecutive_failures": 0,
              "created_at": "2026-12-31T10:00:00Z",
              "updated_at": "2026-12-31T10:00:00Z"
            }
          ]
        }
        """
        let decoded = try FairyJSON.decoder.decode(ConnectionsOverviewResponse.self, from: Data(withEmailJSON.utf8))
        XCTAssertEqual(decoded.emailAccounts.count, 1)
        XCTAssertEqual(decoded.emailAccounts[0].emailAddress, "alice@gmail.com")
        XCTAssertEqual(decoded.emailAccounts[0].status, .connected)
        XCTAssertEqual(decoded.emailAccounts[0].sourceKey, "email:acct-1")

        // Backward-compatible decode when older server omits email_accounts.
        let legacyJSON = """
        {
          "oauth_connectors": [],
          "shared_mcp_servers": [],
          "personal_mcp_servers": [],
          "personal_policy": {
            "allow_personal_mcp": true,
            "max_per_user": 10
          }
        }
        """
        let legacyDecoded = try FairyJSON.decoder.decode(ConnectionsOverviewResponse.self, from: Data(legacyJSON.utf8))
        XCTAssertTrue(legacyDecoded.emailAccounts.isEmpty)
    }

    func testEmailSendApprovalDecodingAndLocalization() throws {
        let json = """
        {
          "id": "appr-email-1",
          "operation_id": "op-email-1",
          "bot_id": "bot-1",
          "message_id": "msg-1",
          "source": "chat",
          "source_key": "email:acct-1",
          "service_label": "alice@gmail.com",
          "tool_call_id": "tc-1",
          "tool_name": "email_send",
          "human_title": "发送邮件",
          "human_fields": [
            {"label": "收件人", "value": "bob@example.com"},
            {"label": "主题", "value": "Q4 Report"},
            {"label": "正文", "value": "Line 1\\nLine 2\\nLine 3\\nLine 4\\nLine 5\\nLine 6", "expandable": true}
          ],
          "risk_level": "write",
          "allow_remember_for_turn": false,
          "status": "pending",
          "execution_target": "server",
          "expires_at": "2026-12-31T10:15:00Z",
          "created_at": "2026-12-31T10:00:00Z",
          "updated_at": "2026-12-31T10:00:00Z"
        }
        """
        let approval = try FairyJSON.decoder.decode(ToolApprovalDTO.self, from: Data(json.utf8))
        XCTAssertEqual(approval.riskLevel, .write)
        XCTAssertEqual(approval.allowRememberForTurn, false)
        XCTAssertEqual(approval.humanFields.count, 3)
        XCTAssertEqual(approval.humanFields[2].expandable, true)

        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: "zh-Hans"), "确认发送")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: "en"), "Send")
        XCTAssertEqual(FairyToolLocalizer.title(for: approval, locale: "zh-Hans"), "发送邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: approval, locale: "en"), "Send email")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "收件人", locale: "en"), "To")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "正文", locale: "en"), "Body")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "To", locale: "zh-Hans"), "收件人")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "Body", locale: "zh-Hans"), "正文")
    }

    func testEmailPresetAuthHintBilingual() {
        let preset = EmailProviderPresetDTO(
            presetID: "qq",
            displayName: "QQ Mail",
            domains: ["qq.com"],
            imapHost: "imap.qq.com",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.qq.com",
            smtpPort: 465,
            smtpTLSMode: .tls,
            authHintZH: "请填写 QQ 邮箱 16 位授权码",
            authHintEN: "Use your 16-character QQ Mail authorization code"
        )
        XCTAssertEqual(preset.authHint(locale: "zh-Hans"), "请填写 QQ 邮箱 16 位授权码")
        XCTAssertEqual(preset.authHint(locale: "en"), "Use your 16-character QQ Mail authorization code")
    }
}
