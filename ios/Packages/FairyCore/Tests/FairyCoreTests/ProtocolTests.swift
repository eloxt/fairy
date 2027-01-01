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

    @Test("Legacy historical todo UIBlock and todo_items decode safely without crashing")
    func legacyTodoHistoricalDecodeCompat() throws {
        let json = """
        {
          "id": "msg_legacy_todo",
          "bot_id": "bot_1",
          "user_id": "usr_1",
          "seq": 42,
          "role": "assistant",
          "content": "Historical reply with legacy todo metadata",
          "status": "completed",
          "ui_blocks": [
            {
              "block_id": "blk_legacy_todo",
              "type": "todo",
              "title": "Old Checklist"
            },
            {
              "block_id": "blk_chart_keep",
              "type": "chart",
              "title": "Revenue",
              "chart": {
                "chart_type": "bar",
                "title": "Revenue",
                "labels": ["Q1"],
                "series": [{ "name": "ARR", "values": [10] }]
              }
            }
          ],
          "todo_items": [
            { "id": "t1", "title": "Legacy step", "status": "completed" }
          ],
          "tool_traces": [
            { "call_id": "tc_old_todo", "tool_name": "todo_write", "succeeded": true, "duration_ms": 5 }
          ],
          "token_count": 42,
          "created_at": "2026-12-30T08:00:00Z",
          "updated_at": "2026-12-30T08:00:01Z"
        }
        """
        let msg = try FairyJSON.decoder.decode(MessageDTO.self, from: Data(json.utf8))
        #expect(msg.id == "msg_legacy_todo")
        #expect(msg.uiBlocks?.count == 2)
        #expect(msg.uiBlocks?.first?.type == .unknown("todo"))
        #expect(msg.uiBlocks?.last?.type == .chart)
        #expect(msg.todoItems?.count == 1)
        #expect(msg.toolTraces?.first?.toolName == "todo_write")

        // Historical SSE envelope with event="todo_updated" decodes cleanly without crashing.
        let todoSSEJSON = """
        {
          "id": "evt_legacy_todo_1",
          "event": "todo_updated",
          "run_id": "run_legacy_1",
          "timestamp": "2026-12-30T08:00:02Z",
          "data": {
            "items": [
              { "id": "t1", "title": "Legacy step", "status": "completed" }
            ]
          }
        }
        """
        let sseEnv = try FairyJSON.decoder.decode(RunSSEEnvelope.self, from: Data(todoSSEJSON.utf8))
        #expect(sseEnv.event == .todoUpdated)
        #expect(sseEnv.runID == "run_legacy_1")

        // Historical todo_write traceSummary renders safely in both zh-Hans and en without leaking removed L10n keys.
        if let legacyTrace = msg.toolTraces?.first {
            let enSummary = FairyToolLocalizer.traceSummary(for: legacyTrace, locale: "en")
            let zhSummary = FairyToolLocalizer.traceSummary(for: legacyTrace, locale: "zh-Hans")
            #expect(!enSummary.contains("tool.title.update_todos"))
            #expect(!zhSummary.contains("tool.title.update_todos"))
            #expect(enSummary.contains("5") && zhSummary.contains("5"))
        }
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

    @Test("P0-2: RunSSEEnvelope and Go zero-value SSEDonePayload with suppressed_no_output decode cleanly")
    func runSSEEnvelopeAndSuppressedNoOutputDonePayload() throws {
        let suppressedEnvelopeJSON = """
        {
          "id": "evt_done_1",
          "event": "done",
          "run_id": "run_quiet_1",
          "timestamp": "2026-12-30T08:00:00.123456Z",
          "data": {
            "message": {
              "id": "",
              "bot_id": "",
              "user_id": "",
              "seq": 0,
              "role": "",
              "content": "",
              "status": "",
              "token_count": 0,
              "created_at": "0001-01-01T00:00:00Z",
              "updated_at": "0001-01-01T00:00:00Z"
            },
            "suppressed_no_output": true
          }
        }
        """
        let env = try FairyJSON.decoder.decode(RunSSEEnvelope.self, from: Data(suppressedEnvelopeJSON.utf8))
        #expect(env.id == "evt_done_1")
        #expect(env.event == .done)
        #expect(env.runID == "run_quiet_1")

        let done = try env.decodeData(SSEDonePayload.self)
        #expect(done.suppressedNoOutput == true)
        #expect(done.message == nil)

        // Non-empty normal done payload still decodes MessageDTO cleanly
        let normalDoneJSON = """
        {
          "message": {
            "id": "msg_done_1",
            "bot_id": "bot_1",
            "user_id": "usr_1",
            "seq": 9,
            "role": "assistant",
            "content": "完成啦",
            "status": "completed",
            "token_count": 12,
            "created_at": "2026-12-30T08:00:00Z",
            "updated_at": "2026-12-30T08:00:01Z"
          },
          "bubble_count": 1
        }
        """
        let normalDone = try FairyJSON.decoder.decode(SSEDonePayload.self, from: Data(normalDoneJSON.utf8))
        #expect(normalDone.message?.id == "msg_done_1")
        #expect(normalDone.bubbleCount == 1)
    }

    @Test("P1-2: Go null slices decode cleanly to empty Swift arrays across all DTOs")
    func goNullSlicesDecodeToEmptyArrays() throws {
        let bots = try FairyJSON.decoder.decode(ListBotsResponse.self, from: Data(#"{"bots":null}"#.utf8))
        #expect(bots.bots.isEmpty)

        let sections = try FairyJSON.decoder.decode(ListBotSectionsResponse.self, from: Data(#"{"sections":null}"#.utf8))
        #expect(sections.sections.isEmpty)

        let messages = try FairyJSON.decoder.decode(
            ListMessagesResponse.self,
            from: Data(#"{"messages":null,"has_more_before":false,"has_more_after":false}"#.utf8)
        )
        #expect(messages.messages.isEmpty)

        let search = try FairyJSON.decoder.decode(
            SearchMessagesResponse.self,
            from: Data(#"{"query":"hello","hits":null}"#.utf8)
        )
        #expect(search.hits.isEmpty)

        let todoSSE = try FairyJSON.decoder.decode(
            SSETodoUpdatedPayload.self,
            from: Data(#"{"message_id":"m1","items":null}"#.utf8)
        )
        #expect(todoSSE.items.isEmpty)

        let syncChanges = try FairyJSON.decoder.decode(
            SyncChangesResponse.self,
            from: Data(#"{"events":null,"latest_seq":10,"has_more":false}"#.utf8)
        )
        #expect(syncChanges.events.isEmpty)

        let syncBootstrapJSON = """
        {
          "user": {
            "id": "u1", "email": "a@b.c", "nickname": "A", "role": "user", "status": "active",
            "token_version": 1, "created_at": "2026-12-30T00:00:00Z", "updated_at": "2026-12-30T00:00:00Z"
          },
          "bots": null,
          "bot_sections": null,
          "models": null,
          "global_memories": null,
          "change_seq": 5,
          "server_time": "2026-12-30T00:00:00Z"
        }
        """
        let boot = try FairyJSON.decoder.decode(SyncBootstrapResponse.self, from: Data(syncBootstrapJSON.utf8))
        #expect(boot.bots.isEmpty && boot.botSections.isEmpty && boot.models.isEmpty && boot.globalMemories.isEmpty)

        let devices = try FairyJSON.decoder.decode(DesktopDevicesChangedEventData.self, from: Data(#"{"devices":null}"#.utf8))
        #expect(devices.devices.isEmpty)

        let clientDevices = try FairyJSON.decoder.decode(ListClientDevicesResponse.self, from: Data(#"{"devices":null}"#.utf8))
        #expect(clientDevices.devices.isEmpty)

        let approvals = try FairyJSON.decoder.decode(ListBotApprovalsResponse.self, from: Data(#"{"approvals":null}"#.utf8))
        #expect(approvals.approvals.isEmpty)

        let qItem = try FairyJSON.decoder.decode(
            ToolQuestionItemDTO.self,
            from: Data(#"{"id":"q1","prompt":"Pick one","options":null}"#.utf8)
        )
        #expect(qItem.options.isEmpty)

        let chart = try FairyJSON.decoder.decode(
            ChartSpecDTO.self,
            from: Data(#"{"chart_type":"bar","title":"T","labels":null,"series":null}"#.utf8)
        )
        #expect(chart.labels.isEmpty && chart.series.isEmpty)

        let series = try FairyJSON.decoder.decode(
            UIChartSeriesDTO.self,
            from: Data(#"{"name":"S","values":null}"#.utf8)
        )
        #expect(series.values.isEmpty)

        let comp = try FairyJSON.decoder.decode(
            UIComparisonDataDTO.self,
            from: Data(#"{"dimensions":null,"options":null}"#.utf8)
        )
        #expect(comp.dimensions.isEmpty && comp.options.isEmpty)

        let summaryCard = try FairyJSON.decoder.decode(
            UISummaryCardDataDTO.self,
            from: Data(#"{"icon_id":"star","title":"Summary","bullets":null}"#.utf8)
        )
        #expect(summaryCard.bullets.isEmpty)

        let checklist = try FairyJSON.decoder.decode(
            UIChecklistDataDTO.self,
            from: Data(#"{"title":"Checklist","items":null}"#.utf8)
        )
        #expect(checklist.items.isEmpty)

        let memRevs = try FairyJSON.decoder.decode(ListMemoryRevisionsResponse.self, from: Data(#"{"revisions":null}"#.utf8))
        #expect(memRevs.revisions.isEmpty)

        let blockItem = try FairyJSON.decoder.decode(
            MemoryBlocklistDTO.self,
            from: Data(#"{"id":"bl1","user_id":"u1","scope":"global","intent_text":"no","normalized_keywords":null,"is_active":true,"created_at":"2026-12-30T00:00:00Z","updated_at":"2026-12-30T00:00:00Z"}"#.utf8)
        )
        #expect(blockItem.normalizedKeywords.isEmpty)

        let blockList = try FairyJSON.decoder.decode(ListMemoryBlocklistResponse.self, from: Data(#"{"items":null}"#.utf8))
        #expect(blockList.items.isEmpty)

        let schedules = try FairyJSON.decoder.decode(
            ListSchedulesResponse.self,
            from: Data(#"{"active":null,"paused":null,"completed":null}"#.utf8)
        )
        #expect(schedules.active.isEmpty && schedules.paused.isEmpty && schedules.completed.isEmpty)

        let conns = try FairyJSON.decoder.decode(
            ConnectionsOverviewResponse.self,
            from: Data(#"{"oauth_connectors":null,"shared_mcp_servers":null,"personal_mcp_servers":null,"personal_policy":{"allow_personal_mcp":true,"max_per_user":5}}"#.utf8)
        )
        #expect(conns.oauthConnectors.isEmpty && conns.sharedMCPServers.isEmpty && conns.personalMCPServers.isEmpty)

        let botConns = try FairyJSON.decoder.decode(
            BotConnectorsResponse.self,
            from: Data(#"{"bot_id":"b1","connectors":null}"#.utf8)
        )
        #expect(botConns.connectors.isEmpty)
    }

    @Test("P1-3: V2.5-A enum values and forward-compatible .unknown(String) round-trip cleanly")
    func v25aAndForwardCompatEnums() throws {
        // 6 V2.5-A values
        #expect(try FairyJSON.decoder.decode(MemoryRevisionAction.self, from: Data(#""sleep_archive""#.utf8)) == .sleepArchive)
        #expect(try FairyJSON.decoder.decode(MemoryRevisionAction.self, from: Data(#""sleep_merge""#.utf8)) == .sleepMerge)
        #expect(try FairyJSON.decoder.decode(MemoryRevisionActor.self, from: Data(#""sleep_consolidator""#.utf8)) == .sleepConsolidator)
        #expect(try FairyJSON.decoder.decode(SyncEntityType.self, from: Data(#""scheduled_send""#.utf8)) == .scheduledSend)
        #expect(try FairyJSON.decoder.decode(UserEventType.self, from: Data(#""scheduled_send_updated""#.utf8)) == .scheduledSendUpdated)
        #expect(try FairyJSON.decoder.decode(ScheduleRunStatus.self, from: Data(#""silent_no_output""#.utf8)) == .silentNoOutput)

        // Forward-compatible unknown values survive decode + re-encode without crashing
        let futureAction = try FairyJSON.decoder.decode(MemoryRevisionAction.self, from: Data(#""future_v4_action""#.utf8))
        #expect(futureAction == .unknown("future_v4_action"))
        #expect(futureAction.rawValue == "future_v4_action")
        let encodedFuture = try String(decoding: FairyJSON.encoder.encode(futureAction), as: UTF8.self)
        #expect(encodedFuture == #""future_v4_action""#)

        let futureEvent = try FairyJSON.decoder.decode(UserEventType.self, from: Data(#""future_sync_event""#.utf8))
        #expect(futureEvent == .unknown("future_sync_event"))

        let futureSSE = try FairyJSON.decoder.decode(SSEEventType.self, from: Data(#""future_sse_type""#.utf8))
        #expect(futureSSE == .unknown("future_sse_type"))
    }
}
