package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV216_E2E_ScheduleSystemEvents_NoReceiptTrace_RetryGuard_AndUnreadZero(t *testing.T) {
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		if callIdx == 0 {
			// First call: LLM invokes schedule_create tool -> should produce system_event, 0 receipt traces.
			args, _ := json.Marshal(map[string]any{
				"title":       "喝水提醒",
				"instruction": "每天上午十点提醒我喝水",
				"kind":        "daily",
				"time_of_day": "10:00",
			})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "tc-sched-1", Name: "schedule_create", Arguments: args}},
			}
		}
		return llm.FakeStreamStep{
			Chunks: []string{"已经为你创建好每天上午 10 点的喝水提醒！"},
		}
	}

	env, token, bot := newV22TestEnv(t, fp, nil, nil)

	// 1. User asks assistant to create a schedule -> LLM calls schedule_create.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "每天上午十点提醒我喝水",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send message: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendData := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, sendData.RunID)

	// Verify ListMessages contains persisted system_event (created) AND assistant message has 0 receipt traces.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=50", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list messages: status=%d body=%s", resp.StatusCode, string(raw))
	}
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages

	var createdSysMsg *protocol.MessageDTO
	for i := range msgs {
		m := msgs[i]
		if m.Role == protocol.MessageRoleSystemEvent && m.SystemEvent != nil && m.SystemEvent.Action == protocol.ScheduleEventCreated {
			cp := m
			createdSysMsg = &cp
		}
		for _, tr := range m.ToolTraces {
			if tr.ToolName == "schedule_create" && strings.EqualFold(tr.CapsuleMode, "receipt") {
				t.Fatalf("schedule_create must NOT emit receipt trace in V2.16, got %+v", tr)
			}
		}
	}
	if createdSysMsg == nil || createdSysMsg.SystemEvent.ScheduleID == "" {
		t.Fatalf("expected persisted created system_event in messages, got %+v", msgs)
	}
	schedID := createdSysMsg.SystemEvent.ScheduleID

	// 2. Retrying a system_event message MUST be rejected with 400.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages/"+createdSysMsg.ID+"/retry", token, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("retrying system_event must return 400, got %d body=%s", resp.StatusCode, string(raw))
	}

	// Mark bot read first so we can verify HTTP schedule edit/delete do NOT increment unread_count or overwrite preview.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/read", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mark read: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	botsBefore := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	previewBefore := botsBefore[0].LastMessagePreview

	// 3. Pure pause/resume via HTTP -> emits ZERO system_events.
	paused := protocol.ScheduleStatusPaused
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/schedules/"+schedID, token, protocol.UpdateScheduleRequest{Status: &paused})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}
	active := protocol.ScheduleStatusActive
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/schedules/"+schedID, token, protocol.UpdateScheduleRequest{Status: &active})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 4. Instruction-only edit via HTTP -> emits updated system_event.
	newInstr := "每天上午十点半提醒我喝温水并拉伸"
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/schedules/"+schedID, token, protocol.UpdateScheduleRequest{
		Instruction: &newInstr,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("edit schedule instruction: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 5. Delete via HTTP -> emits deleted system_event.
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/schedules/"+schedID, token, nil)
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("delete schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Verify exact 3 system_events: created, updated, deleted (and 0 from pause/resume).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=50", token, nil)
	msgsAfter := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	var actions []protocol.ScheduleEventAction
	for _, m := range msgsAfter {
		if m.Role == protocol.MessageRoleSystemEvent && m.SystemEvent != nil {
			actions = append(actions, m.SystemEvent.Action)
		}
	}
	if len(actions) != 3 || actions[0] != protocol.ScheduleEventCreated || actions[1] != protocol.ScheduleEventUpdated || actions[2] != protocol.ScheduleEventDeleted {
		t.Fatalf("expected [created updated deleted] system_events, got %+v", actions)
	}

	// Verify bot unread_count remains 0 and last_message_preview unchanged.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	botsAfter := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	if botsAfter[0].UnreadCount != 0 {
		t.Fatalf("system_events must not increment unread_count, got %d", botsAfter[0].UnreadCount)
	}
	if botsAfter[0].LastMessagePreview != previewBefore {
		t.Fatalf("system_events must not overwrite last_message_preview: before=%q after=%q", previewBefore, botsAfter[0].LastMessagePreview)
	}
}

func TestV216_R1P1_ScheduleCustomTitleWhitespaceEditAndRejectQuotingSystemEvent(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{Chunks: []string{"ok"}})
	env, token, bot := newV22TestEnv(t, fp, nil, nil)

	// 1. Create schedule with explicit custom title.
	customTitle := "晨间日报提醒"
	origInstr := "每天汇总项目进度"
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/schedules", token, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       customTitle,
		Instruction: origInstr,
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:30",
		Timezone:    "Asia/Shanghai",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sc := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data

	// Capture initial system_event count & ID.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=50", token, nil)
	msgsBefore := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	var sysEventID string
	sysCountBefore := 0
	for _, m := range msgsBefore {
		if m.Role == protocol.MessageRoleSystemEvent {
			sysCountBefore++
			sysEventID = m.ID
		}
	}
	if sysCountBefore != 1 || sysEventID == "" {
		t.Fatalf("expected 1 created system_event, got count=%d", sysCountBefore)
	}

	// P1-1: Patch with whitespace-padded identical instruction and nil Title -> custom title MUST stay intact and emit 0 new system_events.
	sameInstrWithSpaces := "  " + origInstr + "  \n"
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/schedules/"+sc.ID, token, protocol.UpdateScheduleRequest{
		Instruction: &sameInstrWithSpaces,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch schedule whitespace instruction: status=%d body=%s", resp.StatusCode, string(raw))
	}
	scAfter := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data
	if scAfter.Title != customTitle {
		t.Fatalf("P1-1: expected custom title %q preserved, got %q", customTitle, scAfter.Title)
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=50", token, nil)
	msgsAfter := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	sysCountAfter := 0
	for _, m := range msgsAfter {
		if m.Role == protocol.MessageRoleSystemEvent {
			sysCountAfter++
		}
	}
	if sysCountAfter != sysCountBefore {
		t.Fatalf("P1-1: whitespace-only instruction edit must emit 0 new system_events, before=%d after=%d", sysCountBefore, sysCountAfter)
	}

	// P1-2: SendMessage with reply_to_message_id pointing to a system_event MUST return 400 ErrValidation.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:          "引用这条系统事件",
		ReplyToMessageID: &sysEventID,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("P1-2: quoting system_event must return HTTP 400, got %d body=%s", resp.StatusCode, string(raw))
	}
}
