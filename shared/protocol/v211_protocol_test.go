package protocol

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/prompttmpl"
)

func TestV211_SendMessageResponse_OmitzeroAndBackwardCompat(t *testing.T) {
	// V2.11 mode: no pre-created assistant placeholder -> omitted on the wire.
	resp := SendMessageResponse{
		RunID:                "run-1",
		UserMessage:          MessageDTO{ID: "u-1", Role: MessageRoleUser, Content: "hi"},
		SupersededMessageIDs: []string{"old-1", "old-2"},
	}
	if resp.HasAssistantMessage() || resp.AssistantMessageID() != "" {
		t.Fatalf("expected HasAssistantMessage=false for zero assistant message")
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal SendMessageResponse: %v", err)
	}
	if strings.Contains(string(raw), `"assistant_message"`) {
		t.Fatalf("zero AssistantMessage should be omitted on the wire, got: %s", raw)
	}
	if !strings.Contains(string(raw), `"superseded_message_ids":["old-1","old-2"]`) {
		t.Fatalf("expected superseded_message_ids in JSON, got: %s", raw)
	}

	// Unmarshaling JSON with explicit null or missing assistant_message must succeed cleanly.
	var decodedNull SendMessageResponse
	if err := json.Unmarshal([]byte(`{"run_id":"run-2","user_message":{"id":"u-2"},"assistant_message":null}`), &decodedNull); err != nil {
		t.Fatalf("unmarshal null assistant_message: %v", err)
	}
	if decodedNull.HasAssistantMessage() {
		t.Fatalf("expected HasAssistantMessage=false for null assistant_message")
	}

	// Legacy mode with populated AssistantMessage must round-trip cleanly.
	legacy := SendMessageResponse{
		RunID:            "run-3",
		UserMessage:      MessageDTO{ID: "u-3"},
		AssistantMessage: MessageDTO{ID: "a-3", Role: MessageRoleAssistant},
	}
	if !legacy.HasAssistantMessage() || legacy.AssistantMessageID() != "a-3" {
		t.Fatalf("expected populated AssistantMessage")
	}
	rawLegacy, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if !strings.Contains(string(rawLegacy), `"assistant_message"`) {
		t.Fatalf("expected assistant_message in legacy JSON: %s", rawLegacy)
	}
}

func TestV211_MessageDTOAndSSEPayloadsJSON(t *testing.T) {
	runID := "run-abc"
	bubble := MessageDTO{
		ID:          "m-1",
		Role:        MessageRoleAssistant,
		Content:     "好的，我帮你查一下。",
		RunID:       &runID,
		BubbleIndex: 0,
		IsCarrier:   false,
	}
	evt := SSEMessageBubblePayload{
		Message:             bubble,
		RunID:               runID,
		ParentUserMessageID: "u-1",
		BubbleIndex:         0,
		HasMoreToolWork:     true,
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal SSEMessageBubblePayload: %v", err)
	}
	var got SSEMessageBubblePayload
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal SSEMessageBubblePayload: %v", err)
	}
	if SSEEventMessageBubble != "message_bubble" {
		t.Fatalf("unexpected SSEEventMessageBubble=%q", SSEEventMessageBubble)
	}
	if got.RunID != runID || got.ParentUserMessageID != "u-1" || !got.HasMoreToolWork || got.Message.RunID == nil || *got.Message.RunID != runID {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	// Extended terminal SSE payloads.
	done := SSEDonePayload{
		Message:            bubble,
		Messages:           []MessageDTO{bubble},
		BubbleCount:        1,
		SuppressedNoOutput: false,
	}
	rawDone, err := json.Marshal(done)
	if err != nil {
		t.Fatalf("marshal SSEDonePayload: %v", err)
	}
	var gotDone SSEDonePayload
	if err := json.Unmarshal(rawDone, &gotDone); err != nil || gotDone.BubbleCount != 1 || len(gotDone.Messages) != 1 {
		t.Fatalf("SSEDonePayload round-trip failed: %+v err=%v", gotDone, err)
	}

	stopped := SSEStoppedPayload{EmptyCanceled: false, BubbleCount: 2}
	rawStopped, err := json.Marshal(stopped)
	if err != nil || !strings.Contains(string(rawStopped), `"bubble_count":2`) {
		t.Fatalf("SSEStoppedPayload marshal failed: %s err=%v", rawStopped, err)
	}

	errPayload := SSEErrorPayload{Code: ErrInternal, Message: "truncated", Retryable: true, PreservedBubbleCount: 1}
	rawErr, err := json.Marshal(errPayload)
	if err != nil || !strings.Contains(string(rawErr), `"preserved_bubble_count":1`) {
		t.Fatalf("SSEErrorPayload marshal failed: %s err=%v", rawErr, err)
	}
}

func TestV211_SyncAndAdminSystemPromptJSON(t *testing.T) {
	started := RunStartedEventData{BotID: "b-1", RunID: "r-1", UserMessageID: "u-1"}
	rawStarted, err := json.Marshal(started)
	if err != nil {
		t.Fatalf("marshal RunStartedEventData: %v", err)
	}
	if strings.Contains(string(rawStarted), `"assistant_message_id"`) {
		t.Fatalf("empty assistant_message_id should be omitted: %s", rawStarted)
	}

	finished := RunFinishedEventData{
		BotID:               "b-1",
		RunID:               "r-1",
		Status:              MessageStatusCompleted,
		BubbleCount:         2,
		NotificationSummary: "明天 10:00 有产品评审",
		SuppressedNoOutput:  false,
	}
	rawFin, err := json.Marshal(finished)
	if err != nil {
		t.Fatalf("marshal RunFinishedEventData: %v", err)
	}
	var gotFin RunFinishedEventData
	if err := json.Unmarshal(rawFin, &gotFin); err != nil || gotFin.BubbleCount != 2 || gotFin.NotificationSummary != "明天 10:00 有产品评审" {
		t.Fatalf("RunFinishedEventData round-trip failed: %+v err=%v", gotFin, err)
	}

	now := time.Date(2026, 12, 29, 9, 30, 0, 0, time.UTC)
	dto := AdminSystemPromptDTO{
		Template:              prompttmpl.DefaultSystemPromptTemplate,
		DefaultTemplate:       prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:             true,
		Version:               0,
		ForceEffectiveVersion: 0,
		UpdatedAt:             &now,
		SHA256Prefix:          prompttmpl.SHA256Prefix(prompttmpl.DefaultSystemPromptTemplate),
		Placeholders:          prompttmpl.SupportedPlaceholders(),
		Validation:            prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
	}
	rawDTO, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal AdminSystemPromptDTO: %v", err)
	}
	var gotDTO AdminSystemPromptDTO
	if err := json.Unmarshal(rawDTO, &gotDTO); err != nil {
		t.Fatalf("unmarshal AdminSystemPromptDTO: %v", err)
	}
	if !gotDTO.IsDefault || len(gotDTO.Placeholders) != 6 || !gotDTO.Validation.Valid {
		t.Fatalf("AdminSystemPromptDTO round-trip failed: %+v", gotDTO)
	}

	expVer := int64(3)
	upd := UpdateAdminSystemPromptRequest{Template: "hello", ApplyImmediately: true, ExpectedVersion: &expVer}
	rawUpd, err := json.Marshal(upd)
	if err != nil || !strings.Contains(string(rawUpd), `"expected_version":3`) {
		t.Fatalf("UpdateAdminSystemPromptRequest marshal failed: %s err=%v", rawUpd, err)
	}

	prevReq := PreviewAdminSystemPromptRequest{Template: "hi", BotName: "Fairy", Timezone: "Asia/Shanghai", EmptyProcedural: true}
	rawPrev, err := json.Marshal(prevReq)
	if err != nil || !strings.Contains(string(rawPrev), `"empty_procedural":true`) {
		t.Fatalf("PreviewAdminSystemPromptRequest marshal failed: %s err=%v", rawPrev, err)
	}
}
