import Foundation
import Testing
@testable import FairyCore

@Suite("Protocol Module Tests")
struct ProtocolTests {
    @Test("AuthDTO encodes and decodes 1:1 snake_case JSON with RFC3339Nano timestamps")
    func authDTORoundTrip() throws {
        let json = """
        {
          "user": {
            "id": "usr_123",
            "email": "alice@example.com",
            "nickname": "Alice",
            "role": "user",
            "status": "active",
            "token_version": 3,
            "created_at": "2026-12-30T08:15:30.123456789Z",
            "updated_at": "2026-12-30T08:15:30Z"
          },
          "access_token": "acc_token_1",
          "access_expires_at": "2026-12-30T09:15:30.5Z",
          "refresh_token": "ref_token_1",
          "refresh_expires_at": "2027-01-29T08:15:30Z"
        }
        """
        let decoded = try FairyJSON.decoder.decode(AuthResponse.self, from: Data(json.utf8))
        #expect(decoded.user.id == "usr_123")
        #expect(decoded.user.email == "alice@example.com")
        #expect(decoded.user.nickname == "Alice")
        #expect(decoded.user.role == .user)
        #expect(decoded.user.status == .active)
        #expect(decoded.user.tokenVersion == 3)
        #expect(decoded.accessToken == "acc_token_1")
        #expect(decoded.refreshToken == "ref_token_1")

        let encoded = try FairyJSON.encoder.encode(decoded)
        let redecoded = try FairyJSON.decoder.decode(AuthResponse.self, from: encoded)
        #expect(redecoded.user.id == decoded.user.id)
        #expect(redecoded.accessToken == decoded.accessToken)
        #expect(redecoded.refreshToken == decoded.refreshToken)
    }

    @Test("BotDTO decodes wire fields and normalizes avatar shape & color")
    func botDTODecodeAndNormalize() throws {
        let json = """
        {
          "id": "bot_1",
          "user_id": "usr_1",
          "name": "研究助手",
          "avatar_icon": "terminal",
          "avatar_color": "violet",
          "section_id": "sec_1",
          "sort_order": 2,
          "pinned_order": 0,
          "is_pinned": true,
          "is_default": false,
          "allow_client_tools": true,
          "last_message_seq": 42,
          "last_message_at": "2026-12-30T08:00:00.123456Z",
          "last_message_preview": "最新回复",
          "last_read_seq": 40,
          "unread_count": 2,
          "active_run_id": "run_99",
          "created_at": "2026-12-01T00:00:00Z",
          "updated_at": "2026-12-30T08:00:00Z"
        }
        """
        let bot = try FairyJSON.decoder.decode(BotDTO.self, from: Data(json.utf8))
        #expect(bot.id == "bot_1")
        #expect(bot.normalizedShape == .square)
        #expect(bot.normalizedColor == .violet)
        #expect(bot.unreadCount == 2)
        #expect(bot.activeRunID == "run_99")
    }

    @Test("MessageDTO with V2.11 multi-bubble, V2.16 system_event, charts, widgets, todos")
    func messageDTOComprehensiveDecode() throws {
        let json = """
        {
          "id": "msg_1",
          "bot_id": "bot_1",
          "user_id": "usr_1",
          "seq": 15,
          "client_msg_id": "cmsg_abc",
          "role": "system_event",
          "content": "已创建定时任务",
          "status": "completed",
          "run_id": "run_1",
          "bubble_index": 2,
          "is_carrier": false,
          "system_event": {
            "type": "schedule_changed",
            "action": "created",
            "schedule_id": "sch_1",
            "title": "每日早报"
          },
          "ui_blocks": [
            {
              "block_id": "blk_chart_1",
              "type": "chart",
              "title": "收入趋势",
              "chart": {
                "chart_type": "line",
                "title": "月度收入",
                "unit": "$",
                "labels": ["Jan", "Feb"],
                "series": [
                  { "name": "ARR", "values": [12.5, 18.2], "semantic_tone": "emerald" }
                ],
                "show_area": true
              }
            }
          ],
          "todo_items": [
            { "id": "t1", "title": "收集资料", "status": "completed" },
            { "id": "t2", "title": "生成报告", "status": "in_progress", "active_form": "正在生成报告" }
          ],
          "token_count": 320,
          "created_at": "2026-12-30T08:00:00Z",
          "updated_at": "2026-12-30T08:00:01Z"
        }
        """
        let msg = try FairyJSON.decoder.decode(MessageDTO.self, from: Data(json.utf8))
        #expect(msg.role == .systemEvent)
        #expect(msg.systemEvent?.type == .scheduleChanged)
        #expect(msg.systemEvent?.action == .created)
        #expect(msg.systemEvent?.title == "每日早报")
        #expect(msg.bubbleIndex == 2)
        #expect(msg.uiBlocks?.count == 1)
        #expect(msg.uiBlocks?.first?.chart?.series.first?.resolvedTone == .emerald)
        #expect(msg.todoItems?.count == 2)
        #expect(TodoListDTO(items: msg.todoItems ?? []).completedCount == 1)
    }

    @Test("UsageSummaryDTO decodes cost_usd_micros and formats $USD cleanly")
    func usageUSDFormatting() throws {
        let periodJSON: (Int64) -> String = { micros in
            """
            {
              "total": {
                "request_count": 3,
                "input_tokens": 1000,
                "cache_write_tokens": 100,
                "cache_read_tokens": 200,
                "output_tokens": 500,
                "cache_hit_rate": 0.2,
                "cost_usd_micros": \(micros)
              },
              "chat_main": {
                "request_count": 2,
                "input_tokens": 800,
                "cache_write_tokens": 100,
                "cache_read_tokens": 200,
                "output_tokens": 400,
                "cache_hit_rate": 0.25,
                "cost_usd_micros": \(micros)
              },
              "background": {
                "request_count": 1,
                "input_tokens": 200,
                "cache_write_tokens": 0,
                "cache_read_tokens": 0,
                "output_tokens": 100,
                "cache_hit_rate": 0.0,
                "cost_usd_micros": 0
              },
              "by_bot": []
            }
            """
        }
        let json = """
        {
          "today": \(periodJSON(4500)),
          "this_month": \(periodJSON(1_250_000)),
          "all_time": \(periodJSON(0))
        }
        """
        let summary = try FairyJSON.decoder.decode(UsageSummaryDTO.self, from: Data(json.utf8))
        #expect(summary.today.total.formattedUSD == "$0.0045")
        #expect(summary.thisMonth.total.formattedUSD == "$1.25")
        #expect(summary.allTime.total.formattedUSD == "$0.00")
    }

    @Test("SendMessageRequest & RegisterPushTokenRequest serialize exact snake_case fields")
    func wireRequestSerialization() throws {
        let sendReq = SendMessageRequest(
            clientMsgID: "c1",
            content: "hello",
            replyToMessageID: "m0",
            attachmentIDs: ["att_1"],
            clientInstanceID: "ios_1",
            targetClientInstanceID: "none"
        )
        let sendJSON = try String(decoding: FairyJSON.encoder.encode(sendReq), as: UTF8.self)
        #expect(sendJSON.contains("\"client_msg_id\":\"c1\""))
        #expect(sendJSON.contains("\"target_client_instance_id\":\"none\""))
        #expect(sendJSON.contains("\"reply_to_message_id\":\"m0\""))

        let pushReq = RegisterPushTokenRequest(
            platform: .ios,
            environment: .production,
            pushToken: "deadbeef",
            bundleID: "com.fairy.app",
            quietHoursEnabled: true,
            quietStartHour: 23,
            quietEndHour: 7,
            timezone: "Asia/Shanghai"
        )
        let pushJSON = try String(decoding: FairyJSON.encoder.encode(pushReq), as: UTF8.self)
        #expect(pushJSON.contains("\"push_token\":\"deadbeef\""))
        #expect(pushJSON.contains("\"environment\":\"production\""))
        #expect(pushJSON.contains("\"quiet_hours_enabled\":true"))
    }

    @Test("AttachmentPolicy enforces 10MB image, 20MB doc, 5 max count, 8192px & 32MP dimensions")
    func attachmentPolicyBoundaries() {
        #expect(AttachmentPolicy.maxImageBytes == 10 * 1024 * 1024)
        #expect(AttachmentPolicy.maxDocumentBytes == 20 * 1024 * 1024)
        #expect(AttachmentPolicy.maxAttachmentsPerMessage == 5)
        #expect(AttachmentPolicy.isWithinImageDimensions(width: 4000, height: 3000) == true)
        #expect(AttachmentPolicy.isWithinImageDimensions(width: 8193, height: 100) == false)
        #expect(AttachmentPolicy.isWithinImageDimensions(width: 8000, height: 8000) == false)
        #expect(AttachmentPolicy.isWithinImageDimensions(width: 0, height: 100) == false)
    }

    @Test("APIResponse envelope decodes both success and structured ERR_CONFLICT error")
    func apiEnvelopeDecode() throws {
        let okJSON = """
        { "data": { "ok": true } }
        """
        let okEnv = try FairyJSON.decoder.decode(APIResponse<OKResponse>.self, from: Data(okJSON.utf8))
        #expect(okEnv.data?.ok == true)
        #expect(okEnv.error == nil)

        let errJSON = """
        {
          "error": {
            "code": "ERR_CONFLICT",
            "message": "Approval already decided"
          }
        }
        """
        let errEnv = try FairyJSON.decoder.decode(APIResponse<EmptyResponseData>.self, from: Data(errJSON.utf8))
        #expect(errEnv.error?.code == .conflict)
        #expect(errEnv.error?.message == "Approval already decided")
    }
}
