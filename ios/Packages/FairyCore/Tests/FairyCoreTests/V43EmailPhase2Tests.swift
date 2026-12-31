import Foundation
import XCTest
@testable import FairyCore

final class V43EmailPhase2Tests: XCTestCase {
    func testEmailAutomationDTODefensiveDecodingRealGoOmittedZeroFields() throws {
        // Real Go JSON omits zero-value unread_streak, consecutive_failures, pause_reason, from_filters, subject_contains.
        let json = Data("""
        {
          "active": [
            {
              "id": "auto-1",
              "bot_id": "bot-1",
              "account_id": "acc-1",
              "account_email": "alice@gmail.com",
              "title": "VIP Client Monitor",
              "folder": "INBOX",
              "from_filters": ["@vipclient.com"],
              "instruction": "Summarize urgent messages",
              "status": "active",
              "created_at": "2026-12-31T08:00:00Z",
              "updated_at": "2026-12-31T08:00:00Z"
            }
          ],
          "paused": [
            {
              "id": "auto-2",
              "bot_id": "bot-1",
              "account_id": "acc-1",
              "title": "Stripe Invoices",
              "instruction": "Extract invoice totals",
              "status": "paused",
              "pause_reason": "unread_spend_guard",
              "unread_streak": 3,
              "created_at": "2026-12-31T08:00:00Z",
              "updated_at": "2026-12-31T09:00:00Z"
            }
          ]
        }
        """.utf8)

        let resp = try FairyJSON.decoder.decode(ListEmailAutomationsResponse.self, from: json)
        XCTAssertEqual(resp.active.count, 1)
        XCTAssertEqual(resp.paused.count, 1)

        let active = resp.active[0]
        XCTAssertEqual(active.id, "auto-1")
        XCTAssertEqual(active.unreadStreak, 0)
        XCTAssertEqual(active.consecutiveFailures, 0)
        XCTAssertEqual(active.pauseReason, .none)
        XCTAssertNil(active.pauseBadgeText(locale: "zh-Hans"))
        XCTAssertTrue(active.matchSummary(locale: "en").contains("@vipclient.com"))

        let paused = resp.paused[0]
        XCTAssertEqual(paused.status, .paused)
        XCTAssertEqual(paused.pauseReason, .unreadSpendGuard)
        XCTAssertEqual(paused.unreadStreak, 3)
        XCTAssertEqual(paused.pauseBadgeText(locale: "zh-Hans"), "连续未读已自动暂停")
        XCTAssertEqual(paused.pauseBadgeText(locale: "en"), "Auto-paused (unread)")

        // [R1-P1-4]: Canonical Go wire value "user_paused" and legacy "manual" both decode to .userPaused.
        XCTAssertEqual(EmailAutomationPauseReason(wireValue: "user_paused"), .userPaused)
        XCTAssertEqual(EmailAutomationPauseReason(wireValue: "manual"), .userPaused)
        XCTAssertEqual(EmailAutomationPauseReason.userPaused.rawValue, "user_paused")

        // [R1-P2-7]: Multi-delimiter filter parser supports ASCII/CJK commas, semicolons, newlines, and deduplicates.
        let parsed = EmailAutomationFilterParser.parse(" @vip.com，alice@acme.io;\n@VIP.COM；bob@acme.io, ")
        XCTAssertEqual(parsed, ["@vip.com", "alice@acme.io", "bob@acme.io"])
    }

    func testSystemEventFormatterEmailAutomationBilingualAndIconSelection() throws {
        // Legacy "email_automation_created" wire payload normalizes to .emailAutomationChanged + .created.
        let legacyJSON = Data("""
        {
          "type": "email_automation_created",
          "automation_id": "auto-legacy",
          "title": "Boss Mail"
        }
        """.utf8)
        let legacyEvt = try FairyJSON.decoder.decode(SystemEventDTO.self, from: legacyJSON)
        XCTAssertEqual(legacyEvt.type, .emailAutomationChanged)
        XCTAssertEqual(legacyEvt.action, .created)
        XCTAssertEqual(legacyEvt.automationID, "auto-legacy")

        let createdMsg = MessageDTO(
            id: "m1",
            botID: "bot-1",
            userID: "u-1",
            role: .systemEvent,
            content: "",
            status: .completed,
            systemEvent: legacyEvt
        )
        XCTAssertEqual(SystemEventFormatter.systemImageName(for: createdMsg), "envelope")
        XCTAssertEqual(SystemEventFormatter.displayText(for: createdMsg, locale: "zh-Hans"), "已创建邮件触发「Boss Mail」")
        XCTAssertEqual(SystemEventFormatter.displayText(for: createdMsg, locale: "en"), "Created email trigger \"Boss Mail\"")

        // Spend Guard Anchor 3 exact bilingual copy check.
        let spendGuardMsg = MessageDTO(
            id: "m2",
            botID: "bot-1",
            userID: "u-1",
            role: .systemEvent,
            content: "",
            status: .completed,
            systemEvent: SystemEventDTO(
                type: .emailAutomationChanged,
                action: .paused,
                automationID: "auto-2",
                title: "VIP 客户",
                reason: "unread_spend_guard"
            )
        )
        XCTAssertEqual(SystemEventFormatter.systemImageName(for: spendGuardMsg), "envelope")
        XCTAssertEqual(
            SystemEventFormatter.displayText(for: spendGuardMsg, locale: "zh-Hans"),
            "已自动暂停邮件触发「VIP 客户」（连续多次未读）"
        )
        XCTAssertEqual(
            SystemEventFormatter.displayText(for: spendGuardMsg, locale: "en"),
            "Auto-paused email trigger \"VIP 客户\" after consecutive unread triggers"
        )

        // Scheduled reminder still uses "clock" icon.
        let schedMsg = MessageDTO(
            id: "m3",
            botID: "bot-1",
            userID: "u-1",
            role: .systemEvent,
            content: "",
            status: .completed,
            systemEvent: SystemEventDTO(type: .scheduleChanged, action: .created, scheduleID: "s1", title: "Daily Standup")
        )
        XCTAssertEqual(SystemEventFormatter.systemImageName(for: schedMsg), "clock")
    }

    func testUserEventTypeEmailAutomationUpdatedAndToolLocalizer() throws {
        let envelopeJSON = Data("""
        {
          "event": "email_automation_updated",
          "user_id": "u-1",
          "change_seq": 42,
          "timestamp": "2026-12-31T10:00:00Z",
          "data": {
            "automation_id": "auto-9",
            "bot_id": "bot-1",
            "deleted": false
          }
        }
        """.utf8)
        let env = try FairyJSON.decoder.decode(SyncEventEnvelope.self, from: envelopeJSON)
        XCTAssertEqual(env.event, .emailAutomationUpdated)

        let createTrace = try FairyJSON.decoder.decode(
            ToolTraceDTO.self,
            from: Data(#"{"call_id":"call-1","tool_name":"email_automation_create","succeeded":true}"#.utf8)
        )
        XCTAssertTrue(
            FairyToolLocalizer.traceSummary(for: createTrace, locale: "zh-Hans").contains("创建邮件触发")
        )
        XCTAssertTrue(
            FairyToolLocalizer.traceSummary(for: createTrace, locale: "en").contains("Create email trigger")
        )
    }

    func testPresetGuardDetectsUsernameAndSMTPUsernameEdits() {
        let gmail = EmailProviderPresetDTO.builtInFallbackPresets.first { $0.presetID == "gmail" }!
        var guardState = EmailFormPresetGuard(
            isEditingExisting: false,
            initialPresetID: "gmail",
            initialSnapshot: EmailFormPresetGuard.ServerSnapshot(preset: gmail)
        )
        // Editing username triggers manual advanced edit protection (R3-P2-4).
        let editedSnap = EmailFormPresetGuard.ServerSnapshot(preset: gmail, username: "custom-login")
        XCTAssertTrue(guardState.handleServerFieldChange(current: editedSnap))
        XCTAssertTrue(guardState.hasManuallyEditedAdvancedServer)
        XCTAssertNil(guardState.inferredPresetOnEmailChange(email: "demo@qq.com", currentPresetID: "gmail"))
    }
}
