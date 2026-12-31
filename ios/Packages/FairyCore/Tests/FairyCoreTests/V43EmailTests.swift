import Foundation
import XCTest
@testable import FairyCore

final class V43EmailTests: XCTestCase {
    /// P0-3 real Go-wire contract test: decodes actual Go `protocol.EmailAccountDTO` JSON
    /// WITHOUT `consecutive_failures` (omitted when zero / older server) and WITH `has_password`,
    /// `send_enabled`, `automation_count`, `smtp_username`, `has_smtp_password`.
    func testP03_RealGoEmailAccountJSONContractWithoutConsecutiveFailures() throws {
        let realGoJSON = """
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
              "id": "550e8400-e29b-41d4-a716-446655440000",
              "provider_preset": "netease_yeah",
              "display_name": "alice@yeah.net",
              "email_address": "alice@yeah.net",
              "username": "alice@yeah.net",
              "has_password": true,
              "imap_host": "imap.yeah.net",
              "imap_port": 993,
              "imap_tls_mode": "tls",
              "send_enabled": false,
              "smtp_host": "",
              "smtp_port": 0,
              "smtp_tls_mode": "tls",
              "allow_private_ip": false,
              "is_default": true,
              "status": "connected",
              "created_at": "2026-12-31T10:00:00Z",
              "updated_at": "2026-12-31T10:00:00Z"
            }
          ]
        }
        """
        let decoded = try FairyJSON.decoder.decode(ConnectionsOverviewResponse.self, from: Data(realGoJSON.utf8))
        XCTAssertEqual(decoded.emailAccounts.count, 1)
        let acct = decoded.emailAccounts[0]
        XCTAssertEqual(acct.emailAddress, "alice@yeah.net")
        XCTAssertEqual(acct.consecutiveFailures, 0)
        XCTAssertTrue(acct.hasPassword)
        XCTAssertFalse(acct.sendEnabled)
        XCTAssertEqual(acct.automationCount, 0)
        XCTAssertEqual(acct.status, .connected)
        XCTAssertEqual(acct.sourceKey, "email:550e8400-e29b-41d4-a716-446655440000")
        // P1-9 non-duplicating title when displayName == emailAddress
        XCTAssertEqual(acct.primaryTitle, "alice@yeah.net")
        XCTAssertNil(acct.secondarySubtitle)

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

    /// P0-4 & P1-6 real Go-wire contract test: decodes actual `GET /v1/connections/email-presets` JSON
    /// using `name_zh`/`name_en` with `requires_imap_id` omitted on non-NetEase presets, and verifies
    /// zero bilingual raw-Chinese leakage in English mode.
    func testP04_P16_RealGoPresetsJSONContractAndBilingualNoLeakage() throws {
        let realGoPresetsJSON = """
        {
          "presets": [
            {
              "preset_id": "gmail",
              "name_zh": "Gmail",
              "name_en": "Gmail",
              "domains": ["gmail.com", "googlemail.com"],
              "imap_host": "imap.gmail.com",
              "imap_port": 993,
              "imap_tls_mode": "tls",
              "smtp_host": "smtp.gmail.com",
              "smtp_port": 465,
              "smtp_tls_mode": "tls",
              "auth_hint_zh": "请使用应用专用密码",
              "auth_hint_en": "Use an App Password"
            },
            {
              "preset_id": "qq",
              "name_zh": "QQ 邮箱",
              "name_en": "QQ Mail",
              "domains": ["qq.com", "foxmail.com"],
              "imap_host": "imap.qq.com",
              "imap_port": 993,
              "imap_tls_mode": "tls",
              "smtp_host": "smtp.qq.com",
              "smtp_port": 465,
              "smtp_tls_mode": "tls",
              "auth_hint_zh": "请填写 16 位授权码",
              "auth_hint_en": "Use your 16-character authorization code"
            },
            {
              "preset_id": "netease_yeah",
              "name_zh": "网易 yeah.net 邮箱",
              "name_en": "NetEase yeah.net Mail",
              "domains": ["yeah.net"],
              "imap_host": "imap.yeah.net",
              "imap_port": 993,
              "imap_tls_mode": "tls",
              "smtp_host": "smtp.yeah.net",
              "smtp_port": 465,
              "smtp_tls_mode": "tls",
              "requires_imap_id": true,
              "auth_hint_zh": "请开启 IMAP/SMTP 并使用客户端授权密码",
              "auth_hint_en": "Enable IMAP/SMTP and use the client authorization password"
            }
          ]
        }
        """
        let decoded = try FairyJSON.decoder.decode(ListEmailPresetsResponse.self, from: Data(realGoPresetsJSON.utf8))
        XCTAssertEqual(decoded.presets.count, 3)
        XCTAssertFalse(decoded.presets[0].requiresIMAPID)
        XCTAssertTrue(decoded.presets[2].requiresIMAPID)
        XCTAssertEqual(decoded.presets[1].localizedName(locale: "zh-Hans"), "QQ 邮箱")
        XCTAssertEqual(decoded.presets[1].localizedName(locale: "en"), "QQ Mail")
        XCTAssertFalse(FairyL10n.containsHan(decoded.presets[1].localizedName(locale: "en")))

        // Built-in fallback presets must contain all 14 entries (13 providers + custom) with zero Han in EN.
        let fallbacks = EmailProviderPresetDTO.builtInFallbackPresets
        XCTAssertEqual(fallbacks.count, 14)
        for p in fallbacks {
            let enName = p.localizedName(locale: "en")
            XCTAssertFalse(enName.isEmpty)
            XCTAssertFalse(FairyL10n.containsHan(enName), "Preset \(p.presetID) leaked Han in EN: \(enName)")
            let enHint = p.authHint(locale: "en")
            XCTAssertFalse(FairyL10n.containsHan(enHint), "Preset \(p.presetID) hint leaked Han in EN: \(enHint)")
        }

        // Verify @yeah.net infers netease_yeah -> imap.yeah.net / smtp.yeah.net
        let inferredYeah = EmailProviderPresetDTO.inferPreset(forEmail: "user@yeah.net")
        XCTAssertEqual(inferredYeah?.presetID, "netease_yeah")
        XCTAssertEqual(inferredYeah?.imapHost, "imap.yeah.net")
        XCTAssertEqual(inferredYeah?.smtpHost, "smtp.yeah.net")
    }

    func testEmailSendApprovalDecodingModesLocalizationAndExpandHeuristic() throws {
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
          "human_title": "回复邮件",
          "human_fields": [
            {"label": "发件箱", "value": "alice@gmail.com"},
            {"label": "收件人", "value": "bob@example.com"},
            {"label": "主题", "value": "Re: Q4 Report"},
            {"label": "正文", "value": "Line 1\\nLine 2\\nLine 3\\nLine 4\\nLine 5\\nLine 6", "expandable": true}
          ],
          "risk_level": "write",
          "allow_remember_for_turn": false,
          "status": "pending",
          "execution_target": "server",
          "ui_meta": {"mode": "reply", "connector_icon": "envelope"},
          "expires_at": "2026-12-31T10:15:00Z",
          "created_at": "2026-12-31T10:00:00Z",
          "updated_at": "2026-12-31T10:00:00Z"
        }
        """
        let approval = try FairyJSON.decoder.decode(ToolApprovalDTO.self, from: Data(json.utf8))
        XCTAssertEqual(approval.riskLevel, .write)
        XCTAssertEqual(approval.allowRememberForTurn, false)
        XCTAssertEqual(approval.humanFields.count, 4)
        XCTAssertEqual(approval.humanFields[3].expandable, true)

        // P1-4 mode-aware titles, sourceBadge for email:, and from / body_preview labels
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: "zh-Hans"), "确认发送")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: "en"), "Send")
        XCTAssertEqual(FairyToolLocalizer.title(for: approval, locale: "zh-Hans"), "回复邮件")
        XCTAssertEqual(FairyToolLocalizer.title(for: approval, locale: "en"), "Reply")
        XCTAssertEqual(FairyToolLocalizer.sourceBadge(for: approval, locale: "zh-Hans"), "邮箱")
        XCTAssertEqual(FairyToolLocalizer.sourceBadge(for: approval, locale: "en"), "Email")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "from", locale: "zh-Hans"), "发件箱")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "发件箱", locale: "en"), "From")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "body_preview", locale: "zh-Hans"), "正文")
        XCTAssertEqual(FairyToolLocalizer.fieldLabel(for: "body_preview", locale: "en"), "Body")

        // P1-10 CJK-aware expand toggle heuristic: 120 Chinese chars (> 5 lines) MUST trigger expand button!
        let zh120 = String(repeating: "这是一段用于测试中文邮件正文折行展开判断的真实业务内容。", count: 5) // 130 Han chars
        XCTAssertTrue(zh120.count < 180)
        XCTAssertTrue(FairyToolLocalizer.shouldShowExpandToggle(for: zh120))
        XCTAssertFalse(FairyToolLocalizer.shouldShowExpandToggle(for: "这是一段简短邮件正文。"))

        // P2-7 .unknown status is treated as terminal
        XCTAssertTrue(ToolApprovalStatus.unknown("uncertain").isTerminal)
    }

    func testAllowRememberForTurnNilDefaultsSecure() throws {
        // P2-9: ensure decoding without allow_remember_for_turn leaves it nil (UI must treat nil as false).
        let json = """
        {
          "id": "appr-email-nil",
          "operation_id": "op-email-nil",
          "bot_id": "bot-1",
          "message_id": "msg-1",
          "source": "chat",
          "source_key": "email:acct-1",
          "service_label": "alice@gmail.com",
          "tool_call_id": "tc-1",
          "tool_name": "email_send",
          "human_title": "发送邮件",
          "human_fields": [],
          "risk_level": "write",
          "status": "pending",
          "expires_at": "2026-12-31T10:15:00Z",
          "created_at": "2026-12-31T10:00:00Z",
          "updated_at": "2026-12-31T10:00:00Z"
        }
        """
        let approval = try FairyJSON.decoder.decode(ToolApprovalDTO.self, from: Data(json.utf8))
        XCTAssertNil(approval.allowRememberForTurn)
    }

    func testP17_EmailFormPresetGuardPreventsOverwritingManualServerEdits() {
        let gmailPreset = EmailProviderPresetDTO.builtInFallbackPresets.first { $0.presetID == "gmail" }!
        var guardState = EmailFormPresetGuard(
            isEditingExisting: false,
            initialPresetID: gmailPreset.presetID,
            initialSnapshot: .init(preset: gmailPreset)
        )

        // R2-P1-3 async SwiftUI `.onChange` simulation:
        // 1. User types foo@qq.com -> infers QQ and programmatically applies QQ preset.
        let inferredQQ = guardState.inferredPresetOnEmailChange(email: "foo@qq.com", currentPresetID: "gmail")
        XCTAssertEqual(inferredQQ?.presetID, "qq")
        let qqSnap = EmailFormPresetGuard.ServerSnapshot(preset: inferredQQ!)
        guardState.recordProgrammaticPresetApply(presetID: inferredQQ!.presetID, snapshot: qqSnap)

        // 2. On next SwiftUI render tick, delayed `.onChange` fires for preset picker & server fields -> MUST NOT lock!
        XCTAssertFalse(guardState.handlePresetSelectionChange(newPresetID: "qq"))
        XCTAssertFalse(guardState.handleServerFieldChange(current: qqSnap))
        XCTAssertFalse(guardState.hasManualPresetSelection)
        XCTAssertFalse(guardState.hasManuallyEditedAdvancedServer)

        // 3. User corrects email to foo@163.com -> MUST still auto-switch to netease_163!
        let inferred163 = guardState.inferredPresetOnEmailChange(email: "foo@163.com", currentPresetID: "qq")
        XCTAssertEqual(inferred163?.presetID, "netease_163")
        let snap163 = EmailFormPresetGuard.ServerSnapshot(preset: inferred163!)
        guardState.recordProgrammaticPresetApply(presetID: inferred163!.presetID, snapshot: snap163)
        XCTAssertFalse(guardState.handlePresetSelectionChange(newPresetID: "netease_163"))
        XCTAssertFalse(guardState.handleServerFieldChange(current: snap163))

        // 4. User manually edits IMAP host in Advanced -> snapshot diverges -> locks auto-overwrite!
        var editedSnap = snap163
        editedSnap.imapHost = "mail.corp.local"
        XCTAssertTrue(guardState.handleServerFieldChange(current: editedSnap))
        XCTAssertTrue(guardState.hasManuallyEditedAdvancedServer)
        XCTAssertNil(guardState.inferredPresetOnEmailChange(email: "alice@gmail.com", currentPresetID: "netease_163"))

        // 5. Genuine manual picker selection locks manual preset selection (and marks custom as manual server).
        XCTAssertTrue(guardState.handlePresetSelectionChange(newPresetID: "custom"))
        XCTAssertTrue(guardState.hasManualPresetSelection)
        XCTAssertTrue(guardState.hasManuallyEditedAdvancedServer)
        XCTAssertNil(guardState.inferredPresetOnEmailChange(email: "alice@163.com", currentPresetID: "custom"))

        // 6. Editing existing account starts locked against auto-overwrite.
        let editGuard = EmailFormPresetGuard(isEditingExisting: true)
        XCTAssertNil(editGuard.inferredPresetOnEmailChange(email: "alice@gmail.com", currentPresetID: "qq"))
    }

    func testR3_ClearSMTPPasswordWireSerializationAndPresetParity() throws {
        let req = UpdateEmailAccountRequest(sendEnabled: true, smtpUsername: "", clearSMTPPassword: true)
        let data = try FairyJSON.encoder.encode(req)
        let json = String(data: data, encoding: .utf8) ?? ""
        XCTAssertTrue(json.contains("\"clear_smtp_password\":true"), "Expected clear_smtp_password:true in JSON: \(json)")

        // Verify R2-P2-7 preset name parity with Go server/internal/email/presets.go
        let byID = Dictionary(uniqueKeysWithValues: EmailProviderPresetDTO.builtInFallbackPresets.map { ($0.presetID, $0) })
        XCTAssertEqual(byID["icloud"]?.nameZh, "iCloud 邮件")
        XCTAssertEqual(byID["outlook"]?.nameZh, "Outlook / Microsoft 365")
        XCTAssertEqual(byID["outlook"]?.nameEn, "Outlook / Microsoft 365")
        XCTAssertEqual(byID["netease_yeah"]?.nameZh, "网易 Yeah 邮箱")
        XCTAssertEqual(byID["netease_yeah"]?.nameEn, "NetEase Yeah Mail")
        XCTAssertEqual(byID["netease_qiye"]?.nameZh, "网易企业邮箱")
        XCTAssertEqual(byID["custom"]?.nameZh, "自定义邮箱 (IMAP/SMTP)")
        XCTAssertTrue(byID["sina"]?.domains.contains("vip.sina.com") == true)
    }
}
