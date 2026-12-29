package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func strPtrV211(s string) *string { return &s }

// v211ReactiveMu serializes MyGo's process-global reactive runtime onto a single simulated UI thread across tests.
var v211ReactiveMu sync.Mutex

func newV211TestApp(t *testing.T, handler http.Handler) (*AppState, *LocalStore, *httptest.Server, *sync.Mutex) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v211.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v211", secrets, srv.Client())
	client.SetTokens("tok-v211", time.Now().Add(time.Hour), "")
	app := NewAppState(st, client, secrets)
	app.SetDispatch(func(fn func()) {
		v211ReactiveMu.Lock()
		defer v211ReactiveMu.Unlock()
		fn()
	})
	app.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-v211",
		Email:    "admin@fairy.test",
		Nickname: "Owner",
		Role:     protocol.RoleAdmin,
		Status:   protocol.UserStatusActive,
	})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{
		ID:        "bot-1",
		UserID:    "u-v211",
		Name:      "Fairy",
		IsDefault: true,
	}})
	app.SetSelectedBotID("bot-1")
	t.Cleanup(func() {
		app.Shutdown()
	})
	return app, st, srv, &v211ReactiveMu
}

func TestV211_SQLiteMigrationAndMultiBubblePersistence(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v211_store.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	msgs := []protocol.MessageDTO{
		{
			ID:        "u-1",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "帮我查下明天上海天气",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now,
		},
		{
			ID:                  "b-1",
			BotID:               "bot-1",
			Seq:                 2,
			Role:                protocol.MessageRoleAssistant,
			Content:             "好的，我帮你查一下，稍等。",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: strPtrV211("u-1"),
			RunID:               strPtrV211("run-1"),
			CreatedAt:           now.Add(time.Second),
		},
		{
			ID:                  "b-2",
			BotID:               "bot-1",
			Seq:                 3,
			Role:                protocol.MessageRoleAssistant,
			Content:             "明天上海晴，14~22°C。",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: strPtrV211("u-1"),
			RunID:               strPtrV211("run-1"),
			CreatedAt:           now.Add(3 * time.Second),
		},
	}
	if err := st.UpsertMessages("u-v211", msgs); err != nil {
		t.Fatalf("UpsertMessages: %v", err)
	}

	got, err := st.ListMessages("u-v211", "bot-1", 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(got))
	}
	for _, idx := range []int{1, 2} {
		if got[idx].ParentUserMessageID == nil || *got[idx].ParentUserMessageID != "u-1" {
			t.Fatalf("msg[%d] ParentUserMessageID=%v, want u-1", idx, got[idx].ParentUserMessageID)
		}
		if got[idx].RunID == nil || *got[idx].RunID != "run-1" {
			t.Fatalf("msg[%d] RunID=%v, want run-1", idx, got[idx].RunID)
		}
	}

	if err := st.DeleteMessages("u-v211", []string{"b-1", "b-2"}); err != nil {
		t.Fatalf("DeleteMessages: %v", err)
	}
	after, err := st.ListMessages("u-v211", "bot-1", 50)
	if err != nil {
		t.Fatalf("ListMessages after delete: %v", err)
	}
	if len(after) != 1 || after[0].ID != "u-1" {
		t.Fatalf("expected only u-1 after DeleteMessages, got %+v", after)
	}
}

func TestV211_PlaceholderFreeSendMessageAndMultiBubbleShimmerStateMachine(t *testing.T) {
	now := time.Now().UTC()
	step1Ch := make(chan struct{})
	toolStartSentCh := make(chan struct{}, 1)
	step2Ch := make(chan struct{})
	step3Ch := make(chan struct{})
	step4Ch := make(chan struct{})
	defer func() {
		select {
		case <-step1Ch:
		default:
			close(step1Ch)
		}
		select {
		case <-step2Ch:
		default:
			close(step2Ch)
		}
		select {
		case <-step3Ch:
		default:
			close(step3Ch)
		}
		select {
		case <-step4Ch:
		default:
			close(step4Ch)
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/bots/bot-1/messages", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
			UserMessage: protocol.MessageDTO{
				ID:        "u-10",
				BotID:     "bot-1",
				Seq:       1,
				Role:      protocol.MessageRoleUser,
				Content:   "查下本周日程",
				Status:    protocol.MessageStatusCompleted,
				CreatedAt: now,
			},
			// V2.11 placeholder-free: AssistantMessage is zero-valued!
			RunID: "run-v211-1",
		}))
	})
	mux.HandleFunc("/v1/runs/run-v211-1/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		writeEv := func(id, ev string, payload any) {
			raw, _ := json.Marshal(map[string]any{"event": ev, "data": payload})
			_, _ = w.Write([]byte("id: " + id + "\nevent: " + ev + "\ndata: " + string(raw) + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}

		// 1. tool_start without <fairy_status> MUST NOT overwrite DefaultThinkingStatus or ToolStatus (AC #13 + P2-9).
		writeEv("1", string(protocol.SSEEventToolStart), protocol.SSEToolStartPayload{
			CallID:        "call-1",
			ToolName:      "web_search",
			DisplayStatus: "正在搜索网络…",
		})
		select {
		case toolStartSentCh <- struct{}{}:
		default:
		}
		<-step1Ch

		// 2. Explicit <fairy_status> switches immediately; rapid second status respects min dwell.
		writeEv("2", string(protocol.SSEEventStatus), protocol.SSEStatusPayload{Text: "正在核对本周日程"})
		writeEv("3", string(protocol.SSEEventStatus), protocol.SSEStatusPayload{Text: "正在整理日程冲突"})
		<-step2Ch

		// 3. Bubble #1 with HasMoreToolWork=true resets Shimmer to DefaultThinkingStatus at 0ms & discards pending.
		writeEv("4", string(protocol.SSEEventMessageBubble), protocol.SSEMessageBubblePayload{
			Message: protocol.MessageDTO{
				ID:                  "b-10-1",
				BotID:               "bot-1",
				Seq:                 2,
				Role:                protocol.MessageRoleAssistant,
				Content:             "好的，我先帮你核对本周日程，稍等。",
				Status:              protocol.MessageStatusCompleted,
				ParentUserMessageID: strPtrV211("u-10"),
				RunID:               strPtrV211("run-v211-1"),
				CreatedAt:           now.Add(time.Second),
			},
			BubbleIndex:     0,
			HasMoreToolWork: true,
		})
		<-step3Ch

		// 4. Bubble #2 with HasMoreToolWork=false enters debounce, followed immediately by done -> cleanly cancelled!
		writeEv("5", string(protocol.SSEEventMessageBubble), protocol.SSEMessageBubblePayload{
			Message: protocol.MessageDTO{
				ID:                  "b-10-2",
				BotID:               "bot-1",
				Seq:                 3,
				Role:                protocol.MessageRoleAssistant,
				Content:             "周三下午 3 点有产品评审会，其余时段空闲。",
				Status:              protocol.MessageStatusCompleted,
				ParentUserMessageID: strPtrV211("u-10"),
				RunID:               strPtrV211("run-v211-1"),
				CreatedAt:           now.Add(2 * time.Second),
			},
			BubbleIndex:     1,
			HasMoreToolWork: false,
		})
		<-step4Ch

		writeEv("6", string(protocol.SSEEventDone), protocol.SSEDonePayload{
			Messages: []protocol.MessageDTO{
				{
					ID:                  "b-10-1",
					BotID:               "bot-1",
					Seq:                 2,
					Role:                protocol.MessageRoleAssistant,
					Content:             "好的，我先帮你核对本周日程，稍等。",
					Status:              protocol.MessageStatusCompleted,
					ParentUserMessageID: strPtrV211("u-10"),
					RunID:               strPtrV211("run-v211-1"),
					CreatedAt:           now.Add(time.Second),
				},
				{
					ID:                  "b-10-2",
					BotID:               "bot-1",
					Seq:                 3,
					Role:                protocol.MessageRoleAssistant,
					Content:             "周三下午 3 点有产品评审会，其余时段空闲。",
					Status:              protocol.MessageStatusCompleted,
					ParentUserMessageID: strPtrV211("u-10"),
					RunID:               strPtrV211("run-v211-1"),
					CreatedAt:           now.Add(2 * time.Second),
				},
			},
		})
	})

	app, st, _, uiMu := newV211TestApp(t, mux)
	peekMsgs := func() []protocol.MessageDTO {
		uiMu.Lock()
		defer uiMu.Unlock()
		return append([]protocol.MessageDTO(nil), app.Messages.Peek()...)
	}
	// Use fast timings for deterministic unit testing while exercising real timers.
	app.SetShimmerTimingsForTest(60*time.Millisecond, 90*time.Millisecond)

	resp, err := app.SendMessage(context.Background(), "bot-1", "查下本周日程", nil)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if resp.HasAssistantMessage() {
		t.Fatalf("expected placeholder-free response with empty AssistantMessage")
	}

	// Verify ZERO empty assistant placeholder row exists!
	msgs := peekMsgs()
	if len(msgs) != 1 || msgs[0].ID != "u-10" || msgs[0].Role != protocol.MessageRoleUser {
		t.Fatalf("expected only user message u-10 without empty assistant placeholder, got %+v", msgs)
	}

	// Wait for tool_start to be sent; BOTH StatusText and ToolStatus MUST ignore tool_start (AC #13 + P2-9)!
	run := app.ActiveRunForBot("bot-1")
	if run == nil {
		t.Fatalf("expected active run attached")
	}
	select {
	case <-toolStartSentCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for tool_start SSE write")
	}
	time.Sleep(25 * time.Millisecond)
	if got := run.GetToolStatus(); got != "" {
		t.Fatalf("P2-9 violated: tool_start wrote ToolStatus=%q, want empty", got)
	}
	if got := run.GetStatusText(); got != DefaultThinkingStatus {
		t.Fatalf("AC #13 violated: tool_start overwrote StatusText to %q, want %q", got, DefaultThinkingStatus)
	}

	// Advance to step 2: first status applies immediately; second waits for min dwell (90ms).
	close(step1Ch)
	waitUntil(t, 2*time.Second, func() bool { return run.GetStatusText() == "正在核对本周日程" })
	// After min dwell, queued second status swaps in!
	waitUntil(t, 2*time.Second, func() bool { return run.GetStatusText() == "正在整理日程冲突" })

	// Advance to step 3: bubble #1 arrives with HasMoreToolWork=true -> immediate 0ms reset to DefaultThinkingStatus.
	close(step2Ch)
	waitUntil(t, 2*time.Second, func() bool {
		for _, m := range peekMsgs() {
			if m.ID == "b-10-1" {
				return true
			}
		}
		return false
	})
	if got := run.GetStatusText(); got != DefaultThinkingStatus {
		t.Fatalf("expected HasMoreToolWork=true to move Shimmer down to %q immediately, got %q", DefaultThinkingStatus, got)
	}

	// Advance to step 4: bubble #2 arrives with HasMoreToolWork=false -> Shimmer hides during 60ms debounce.
	close(step3Ch)
	waitUntil(t, 2*time.Second, func() bool {
		for _, m := range peekMsgs() {
			if m.ID == "b-10-2" {
				return true
			}
		}
		return false
	})
	if got := run.GetStatusText(); got != "" {
		t.Fatalf("expected Shimmer hidden during post-bubble debounce, got %q", got)
	}

	// Send done immediately before debounce expires -> terminal cleanup, no post-done Shimmer resurrection!
	close(step4Ch)
	waitUntil(t, 2*time.Second, func() bool { return app.ActiveRunForBot("bot-1") == nil })
	time.Sleep(100 * time.Millisecond)
	if got := run.GetStatusText(); got != "" {
		t.Fatalf("expected Shimmer to stay empty after done, got %q", got)
	}

	// Verify both bubbles persisted in SQLite with parent_user_message_id and run_id.
	persisted, err := st.ListMessages("u-v211", "bot-1", 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(persisted) != 3 {
		t.Fatalf("expected 3 persisted messages (u-10, b-10-1, b-10-2), got %d", len(persisted))
	}
}

func TestV211_LazyCarrierInteractionHidesShimmer(t *testing.T) {
	now := time.Now().UTC()
	releaseCh := make(chan struct{})
	var closeOnce sync.Once
	closeRelease := func() { closeOnce.Do(func() { close(releaseCh) }) }
	defer closeRelease()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/runs/run-carrier/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		writeEv := func(id, ev string, payload any) {
			raw, _ := json.Marshal(map[string]any{"event": ev, "data": payload})
			_, _ = w.Write([]byte("id: " + id + "\nevent: " + ev + "\ndata: " + string(raw) + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
		writeEv("1", string(protocol.SSEEventStatus), protocol.SSEStatusPayload{Text: "正在准备日程变更"})
		writeEv("2", string(protocol.SSEEventApprovalRequired), protocol.SSEApprovalRequiredPayload{
			Approval: &protocol.ToolApprovalDTO{
				ID:         "ap-lazy-1",
				BotID:      "bot-1",
				MessageID:  "carrier-1",
				HumanTitle: "在 Google 日历创建日程",
				RiskLevel:  protocol.ToolApprovalRiskWrite,
				Status:     protocol.ToolApprovalPending,
				CreatedAt:  now,
			},
		})
		<-releaseCh
	})

	app, _, _, uiMu := newV211TestApp(t, mux)
	peekMsgs := func() []protocol.MessageDTO {
		uiMu.Lock()
		defer uiMu.Unlock()
		return append([]protocol.MessageDTO(nil), app.Messages.Peek()...)
	}
	uiMu.Lock()
	app.Messages.Set([]protocol.MessageDTO{{
		ID:        "u-carrier",
		BotID:     "bot-1",
		Seq:       1,
		Role:      protocol.MessageRoleUser,
		Content:   "帮我加个日程",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now,
	}})
	uiMu.Unlock()

	run := app.AttachRunStream("bot-1", "run-carrier", "u-carrier", "")
	waitUntil(t, 2*time.Second, func() bool {
		for _, m := range peekMsgs() {
			if m.ID == "carrier-1" && len(m.Approvals) == 1 {
				return true
			}
		}
		return false
	})
	if got := run.GetStatusText(); got != "" {
		t.Fatalf("expected Shimmer cleared on approval_required, got %q", got)
	}
	var found protocol.MessageDTO
	for _, m := range peekMsgs() {
		if m.ID == "carrier-1" {
			found = m
		}
	}
	if !IsEmptyLazyCarrier(found) {
		t.Fatalf("expected carrier-1 to satisfy IsEmptyLazyCarrier, got %+v", found)
	}
	closeRelease()
}

func TestV211_RetryGroupSupersedeTombstoneAndPartialFailure(t *testing.T) {
	now := time.Now().UTC()
	var retryCalled atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/bots/bot-1/messages/u-20/retry", func(w http.ResponseWriter, r *http.Request) {
		retryCalled.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
			UserMessage: protocol.MessageDTO{
				ID:        "u-20",
				BotID:     "bot-1",
				Seq:       1,
				Role:      protocol.MessageRoleUser,
				Content:   "查资料",
				Status:    protocol.MessageStatusCompleted,
				CreatedAt: now,
			},
			RunID:                "run-retry-20",
			SupersededMessageIDs: []string{"b-20-1", "b-20-2"},
		}))
	})
	mux.HandleFunc("/v1/runs/run-retry-20/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		raw, _ := json.Marshal(map[string]any{
			"event": protocol.SSEEventDone,
			"data": protocol.SSEDonePayload{
				Messages: []protocol.MessageDTO{{
					ID:                  "b-20-new",
					BotID:               "bot-1",
					Seq:                 4,
					Role:                protocol.MessageRoleAssistant,
					Content:             "重试后的完整结果。",
					Status:              protocol.MessageStatusCompleted,
					ParentUserMessageID: strPtrV211("u-20"),
					RunID:               strPtrV211("run-retry-20"),
					CreatedAt:           now.Add(5 * time.Second),
				}},
			},
		})
		_, _ = w.Write([]byte("id: 1\nevent: done\ndata: " + string(raw) + "\n\n"))
		if fl != nil {
			fl.Flush()
		}
	})

	app, st, _, uiMu := newV211TestApp(t, mux)
	peekMsgs := func() []protocol.MessageDTO {
		uiMu.Lock()
		defer uiMu.Unlock()
		return append([]protocol.MessageDTO(nil), app.Messages.Peek()...)
	}
	initial := []protocol.MessageDTO{
		{ID: "u-20", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "查资料", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "b-20-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "好的，我先查一下。", Status: protocol.MessageStatusCompleted, ParentUserMessageID: strPtrV211("u-20"), RunID: strPtrV211("run-old"), CreatedAt: now.Add(time.Second)},
		{ID: "b-20-2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant, Content: "半截结果", Status: protocol.MessageStatusCompleted, ParentUserMessageID: strPtrV211("u-20"), RunID: strPtrV211("run-old"), CreatedAt: now.Add(2 * time.Second)},
	}
	_ = st.UpsertMessages("u-v211", initial)
	app.setCachedBotMessages("bot-1", initial)
	app.setTurnFailure(TurnFailureInfo{
		BotID:                "bot-1",
		UserMsgID:            "u-20",
		Kind:                 TurnFailureError,
		Message:              "后续输出中断",
		PreservedBubbleCount: 2,
	})

	if _, err := app.RetryUserMessage(context.Background(), "bot-1", initial[0]); err != nil {
		t.Fatalf("RetryUserMessage: %v", err)
	}
	if retryCalled.Load() != 1 {
		t.Fatalf("expected 1 retry call, got %d", retryCalled.Load())
	}

	waitUntil(t, 2*time.Second, func() bool {
		return app.ActiveRunForBot("bot-1") == nil && len(peekMsgs()) == 2
	})
	// Old superseded bubbles must be gone from Signals AND SQLite AND blocked from resurrection!
	for _, m := range peekMsgs() {
		if m.ID == "b-20-1" || m.ID == "b-20-2" {
			t.Fatalf("superseded bubble %s leaked back into Messages", m.ID)
		}
	}
	uiMu.Lock()
	_, stillErr := app.TurnFailures.Peek()["u-20"]
	uiMu.Unlock()
	if stillErr {
		t.Fatalf("expected TurnFailures[u-20] cleared after retry")
	}

	// Tombstone anti-resurrection check: stale authoritative fetch with old bubbles must NOT resurrect them.
	reconciled, _ := app.Ledger().ApplyAuthoritativeFetch("bot-1", []protocol.MessageDTO{initial[0], initial[1], initial[2]}, time.Now().Add(-time.Second), "", "", "")
	for _, m := range reconciled {
		if m.ID == "b-20-1" || m.ID == "b-20-2" {
			t.Fatalf("tombstone anti-resurrection failed for %s", m.ID)
		}
	}

	persisted, _ := st.ListMessages("u-v211", "bot-1", 50)
	for _, m := range persisted {
		if m.ID == "b-20-1" || m.ID == "b-20-2" {
			t.Fatalf("superseded bubble %s still persisted in SQLite", m.ID)
		}
	}
}

func TestV211_PartialFailureAndStoppedEventsPreserveBubbles(t *testing.T) {
	now := time.Now().UTC()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/runs/run-err/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		writeEv := func(id, ev string, payload any) {
			raw, _ := json.Marshal(map[string]any{"event": ev, "data": payload})
			_, _ = w.Write([]byte("id: " + id + "\nevent: " + ev + "\ndata: " + string(raw) + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
		writeEv("1", string(protocol.SSEEventMessageBubble), protocol.SSEMessageBubblePayload{
			Message: protocol.MessageDTO{
				ID:                  "b-err-1",
				BotID:               "bot-1",
				Seq:                 2,
				Role:                protocol.MessageRoleAssistant,
				Content:             "好的，正在查询中。",
				Status:              protocol.MessageStatusCompleted,
				ParentUserMessageID: strPtrV211("u-err"),
				RunID:               strPtrV211("run-err"),
				CreatedAt:           now.Add(time.Second),
			},
			BubbleIndex:     0,
			HasMoreToolWork: true,
		})
		writeEv("2", string(protocol.SSEEventError), protocol.SSEErrorPayload{
			Message:              "后续输出被截断，已保留上方消息",
			PreservedBubbleCount: 1,
		})
	})
	mux.HandleFunc("/v1/runs/run-stop/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		writeEv := func(id, ev string, payload any) {
			raw, _ := json.Marshal(map[string]any{"event": ev, "data": payload})
			_, _ = w.Write([]byte("id: " + id + "\nevent: " + ev + "\ndata: " + string(raw) + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
		writeEv("1", string(protocol.SSEEventMessageBubble), protocol.SSEMessageBubblePayload{
			Message: protocol.MessageDTO{
				ID:                  "b-stop-1",
				BotID:               "bot-1",
				Seq:                 4,
				Role:                protocol.MessageRoleAssistant,
				Content:             "先汇报前半段进展。",
				Status:              protocol.MessageStatusCompleted,
				ParentUserMessageID: strPtrV211("u-stop"),
				RunID:               strPtrV211("run-stop"),
				CreatedAt:           now.Add(3 * time.Second),
			},
			BubbleIndex:     0,
			HasMoreToolWork: true,
		})
		writeEv("2", string(protocol.SSEEventStopped), protocol.SSEStoppedPayload{
			BubbleCount: 1,
		})
	})

	app, _, _, uiMu := newV211TestApp(t, mux)
	peekTF := func(uid string) (TurnFailureInfo, bool) {
		uiMu.Lock()
		defer uiMu.Unlock()
		v, ok := app.TurnFailures.Peek()[uid]
		return v, ok
	}
	app.setCachedBotMessages("bot-1", []protocol.MessageDTO{
		{ID: "u-err", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "问题 1", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})
	app.AttachRunStream("bot-1", "run-err", "u-err", "")
	waitUntil(t, 2*time.Second, func() bool {
		_, ok := peekTF("u-err")
		return ok && app.ActiveRunForBot("bot-1") == nil
	})
	tfErr, _ := peekTF("u-err")
	if tfErr.Kind != TurnFailureError || tfErr.PreservedBubbleCount != 1 {
		t.Fatalf("unexpected TurnFailureError: %+v", tfErr)
	}

	uiMu.Lock()
	curMsgs := append([]protocol.MessageDTO(nil), app.Messages.Peek()...)
	uiMu.Unlock()
	app.setCachedBotMessages("bot-1", append(curMsgs, protocol.MessageDTO{
		ID: "u-stop", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleUser, Content: "问题 2", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(2 * time.Second),
	}))
	app.AttachRunStream("bot-1", "run-stop", "u-stop", "")
	waitUntil(t, 2*time.Second, func() bool {
		_, ok := peekTF("u-stop")
		return ok && app.ActiveRunForBot("bot-1") == nil
	})
	tfStop, _ := peekTF("u-stop")
	if tfStop.Kind != TurnFailureStopped || tfStop.PreservedBubbleCount != 1 {
		t.Fatalf("unexpected TurnFailureStopped: %+v", tfStop)
	}
}

func TestV211_UserEventUnreadAndSingleFireNotification(t *testing.T) {
	app, _, _, _ := newV211TestApp(t, http.NotFoundHandler())
	app.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-v211", Name: "Fairy", IsDefault: true},
		{ID: "bot-2", UserID: "u-v211", Name: "巡检助手"},
	})
	app.SetSelectedBotID("bot-1") // bot-2 is backgrounded

	type notifyRec struct {
		botID, botName, summary string
	}
	var notified []notifyRec
	app.OnRunFinishedNotify = func(botID, botName, summary string) {
		notified = append(notified, notifyRec{botID: botID, botName: botName, summary: summary})
	}

	// 1. Empty lazy carrier MUST NOT increment unread or overwrite preview.
	rawCarrier, _ := json.Marshal(protocol.MessageCreatedEventData{
		BotID: "bot-2",
		Message: protocol.MessageDTO{
			ID:      "c-bg",
			BotID:   "bot-2",
			Seq:     1,
			Role:    protocol.MessageRoleAssistant,
			Content: "",
			Status:  protocol.MessageStatusCompleted,
			Approvals: []protocol.ToolApprovalDTO{{
				ID:     "ap-bg",
				Status: protocol.ToolApprovalPending,
			}},
		},
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventMessageCreated}, rawCarrier)
	if app.Bots.Peek()[1].UnreadCount != 0 {
		t.Fatalf("empty lazy carrier must not increment unread, got %d", app.Bots.Peek()[1].UnreadCount)
	}

	// 2. Two visible bubbles increment unread to 2 and strip hidden tags from preview.
	for i, txt := range []string{"<fairy_status>内部</fairy_status>好的，先查一下。", "明日 10 点有例会，请准时参加。"} {
		rawMsg, _ := json.Marshal(protocol.MessageCreatedEventData{
			BotID: "bot-2",
			Message: protocol.MessageDTO{
				ID:      "m-bg-" + string(rune('1'+i)),
				BotID:   "bot-2",
				Seq:     int64(i + 2),
				Role:    protocol.MessageRoleAssistant,
				Content: txt,
				Status:  protocol.MessageStatusCompleted,
			},
		})
		app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventMessageCreated}, rawMsg)
	}
	if got := app.Bots.Peek()[1].UnreadCount; got != 2 {
		t.Fatalf("expected unread=2 for two visible bubbles, got %d", got)
	}
	if strings.Contains(app.Bots.Peek()[1].LastMessagePreview, "fairy_status") {
		t.Fatalf("hidden tag leaked into preview: %q", app.Bots.Peek()[1].LastMessagePreview)
	}

	// 3. SuppressedNoOutput run_finished fires ZERO notifications (AC #8).
	rawSuppressed, _ := json.Marshal(protocol.RunFinishedEventData{
		BotID:              "bot-2",
		RunID:              "run-silent",
		Status:             protocol.MessageStatusCompleted,
		SuppressedNoOutput: true,
		Preview:            "should not notify",
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventRunFinished}, rawSuppressed)
	if len(notified) != 0 {
		t.Fatalf("SuppressedNoOutput must fire 0 notifications, got %+v", notified)
	}

	// 4. Normal run_finished fires ONCE using NotificationSummary!
	rawFinished, _ := json.Marshal(protocol.RunFinishedEventData{
		BotID:               "bot-2",
		RunID:               "run-remind",
		Status:              protocol.MessageStatusCompleted,
		NotificationSummary: "明天上午 10 点产品例会提醒",
		Preview:             "更长的正文内容",
		BubbleCount:         2,
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventRunFinished}, rawFinished)
	if len(notified) != 1 || notified[0].summary != "明天上午 10 点产品例会提醒" {
		t.Fatalf("expected 1 notification with NotificationSummary, got %+v", notified)
	}
}

func TestV211_QuickChatTurnHelpers(t *testing.T) {
	msgs := []protocol.MessageDTO{
		{ID: "u-q", Role: protocol.MessageRoleUser, Content: "帮我查"},
		{ID: "b-q1", Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrV211("u-q"), Content: "好的，先查一下。"},
		{ID: "c-q", Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrV211("u-q"), Content: "", Approvals: []protocol.ToolApprovalDTO{{ID: "ap-q", Status: protocol.ToolApprovalPending}}},
		{ID: "b-q2", Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrV211("u-q"), Content: "最终答案是 42。"},
	}
	turn := QuickChatTurnMessages(msgs, "u-q", "", "")
	if len(turn) != 3 {
		t.Fatalf("expected 3 turn messages, got %d", len(turn))
	}
	bubbles := QuickChatTurnBubbles(msgs, "u-q", "", "")
	if len(bubbles) != 2 || bubbles[0].ID != "b-q1" || bubbles[1].ID != "b-q2" {
		t.Fatalf("expected 2 visible bubbles skipping empty carrier, got %+v", bubbles)
	}
	approvals, questions := QuickChatTurnCards(msgs, "u-q", "", "")
	if len(approvals) != 1 || approvals[0].ID != "ap-q" || len(questions) != 0 {
		t.Fatalf("expected 1 approval ap-q and 0 questions, got %+v / %+v", approvals, questions)
	}
	if got := LatestVisibleBubbleContent(bubbles); got != "最终答案是 42。" {
		t.Fatalf("LatestVisibleBubbleContent = %q, want 最终答案是 42。", got)
	}
}

func TestV211_AdminSystemPromptAPIValidationConflictAndLogout(t *testing.T) {
	var (
		mu      sync.Mutex
		version int64 = 1
		tpl           = prompttmpl.DefaultSystemPromptTemplate
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/admin/system-prompt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			dto := protocol.AdminSystemPromptDTO{
				Template:        tpl,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       tpl == prompttmpl.DefaultSystemPromptTemplate,
				Version:         version,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(tpl),
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(dto))
		case http.MethodPut:
			var req protocol.UpdateAdminSystemPromptRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()
			if req.ExpectedVersion != nil && *req.ExpectedVersion != version {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    protocol.ErrConflict,
						"message": "版本冲突",
						"details": map[string]any{"current_version": version},
					},
				})
				return
			}
			val := prompttmpl.ValidateTemplate(req.Template)
			if !val.Valid {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    protocol.ErrValidation,
						"message": val.Blockers[0].Message,
						"details": map[string]any{"blockers": val.Blockers, "warnings": val.Warnings},
					},
				})
				return
			}
			version++
			tpl = req.Template
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminSystemPromptDTO{
				Template:        tpl,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       false,
				Version:         version,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      val,
			}))
		}
	})
	mux.HandleFunc("/v1/admin/system-prompt/reset", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		version++
		tpl = prompttmpl.DefaultSystemPromptTemplate
		dto := protocol.AdminSystemPromptDTO{
			Template:        tpl,
			DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
			IsDefault:       true,
			Version:         version,
			Placeholders:    prompttmpl.SupportedPlaceholders(),
			Validation:      prompttmpl.ValidateTemplate(tpl),
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.OK(dto))
	})
	mux.HandleFunc("/v1/admin/system-prompt/preview", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.PreviewAdminSystemPromptRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		vars := prompttmpl.DefaultPreviewVars(time.Now(), req.BotName, req.Timezone, req.EmptyProcedural)
		rendered, _ := prompttmpl.RenderTemplate(req.Template, vars)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.OK(protocol.PreviewAdminSystemPromptResponse{
			Rendered:   rendered,
			RuneCount:  len([]rune(rendered)),
			EstTokens:  prompttmpl.EstimateTokens(rendered),
			SampleVars: vars,
			Validation: prompttmpl.ValidateTemplate(req.Template),
		}))
	})

	app, _, _, _ := newV211TestApp(t, mux)
	ctx := context.Background()

	// 1. Load
	got, err := app.LoadAdminSystemPrompt(ctx)
	if err != nil || got.Version != 1 || !got.IsDefault {
		t.Fatalf("LoadAdminSystemPrompt got=%+v err=%v", got, err)
	}

	// 2. 400 ERR_VALIDATION typed error
	v1 := int64(1)
	_, err = app.UpdateAdminSystemPrompt(ctx, protocol.UpdateAdminSystemPromptRequest{
		Template:        "Bad {{current_time}}",
		ExpectedVersion: &v1,
	})
	var valErr *AdminSystemPromptValidationError
	if !errors.As(err, &valErr) || len(valErr.Blockers) == 0 {
		t.Fatalf("expected AdminSystemPromptValidationError, got %v", err)
	}

	// 3. 409 ERR_CONFLICT typed error
	staleVer := int64(99)
	_, err = app.UpdateAdminSystemPrompt(ctx, protocol.UpdateAdminSystemPromptRequest{
		Template:        prompttmpl.DefaultSystemPromptTemplate + "\nCustom",
		ExpectedVersion: &staleVer,
	})
	var conflictErr *AdminSystemPromptConflictError
	if !errors.As(err, &conflictErr) || conflictErr.CurrentVersion != 1 {
		t.Fatalf("expected AdminSystemPromptConflictError(CurrentVersion=1), got %v", err)
	}

	// 4. Valid save + preview + reset
	updated, err := app.UpdateAdminSystemPrompt(ctx, protocol.UpdateAdminSystemPromptRequest{
		Template:         "Custom header rule\n" + prompttmpl.DefaultSystemPromptTemplate,
		ApplyImmediately: true,
		ExpectedVersion:  &v1,
	})
	if err != nil || updated.Version != 2 || updated.IsDefault {
		t.Fatalf("UpdateAdminSystemPrompt got=%+v err=%v", updated, err)
	}
	prev, err := app.PreviewAdminSystemPrompt(ctx, protocol.PreviewAdminSystemPromptRequest{
		Template:        updated.Template,
		BotName:         "Fairy",
		Timezone:        "Asia/Shanghai",
		EmptyProcedural: true,
	})
	if err != nil || strings.Contains(prev.Rendered, "{{bot_name}}") || strings.Contains(prev.Rendered, "## Interaction & Workflow Preferences") {
		t.Fatalf("PreviewAdminSystemPrompt unexpected result: %+v err=%v", prev, err)
	}
	resetDTO, err := app.ResetAdminSystemPrompt(ctx, protocol.ResetAdminSystemPromptRequest{ApplyImmediately: false})
	if err != nil || resetDTO.Version != 3 || !resetDTO.IsDefault {
		t.Fatalf("ResetAdminSystemPrompt got=%+v err=%v", resetDTO, err)
	}

	// 5. Logout isolation clears AdminSystemPrompt and TurnFailures
	app.setTurnFailure(TurnFailureInfo{BotID: "bot-1", UserMsgID: "u-x", Kind: TurnFailureError, Message: "err"})
	app.Logout(ctx, false)
	if app.AdminSystemPrompt.Peek() != nil {
		t.Fatalf("expected AdminSystemPrompt cleared on Logout")
	}
	if len(app.TurnFailures.Peek()) != 0 {
		t.Fatalf("expected TurnFailures cleared on Logout")
	}
}

func waitUntil(t *testing.T, timeout time.Duration, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

func TestV211_ShimmerTimerRaceGhostAndStaleHandle(t *testing.T) {
	// Subtest 1: Deterministic Unlock-to-dispatch gap — ClearShimmerTerminal / HandleBubbleDelivered
	// interleaving BEFORE queued dispatch closures run MUST NEVER resurrect a ghost Shimmer.
	t.Run("no_ghost_shimmer_on_delayed_dispatch", func(t *testing.T) {
		var qMu sync.Mutex
		var queue []func()
		enqueue := func(fn func()) {
			qMu.Lock()
			queue = append(queue, fn)
			qMu.Unlock()
		}
		drain := func() {
			for {
				qMu.Lock()
				if len(queue) == 0 {
					qMu.Unlock()
					return
				}
				batch := queue
				queue = nil
				qMu.Unlock()
				for _, fn := range batch {
					fn()
				}
			}
		}

		// Case A: dwellTimer fires and queues dispatch, then ClearShimmerTerminal runs before drain.
		runA := &ActiveRunStream{
			RunID:              "run-ghost-a",
			statusText:         DefaultThinkingStatus,
			StatusText:         ui.NewSignal(DefaultThinkingStatus),
			ToolStatus:         ui.NewSignal(""),
			minStatusDwell:     10 * time.Millisecond,
			postBubbleDebounce: 10 * time.Millisecond,
		}
		runA.ApplyServerStatus("第一阶段状态", enqueue)
		runA.ApplyServerStatus("第二阶段队列状态", enqueue)
		time.Sleep(25 * time.Millisecond) // dwellTimer has fired and enqueued its dispatch closure
		runA.ClearShimmerTerminal(enqueue)
		drain()
		if got := runA.StatusText.Peek(); got != "" {
			t.Fatalf("ghost Shimmer resurrected after dwellTimer + ClearShimmerTerminal: got %q", got)
		}

		// Case B: debounceTimer fires and queues dispatch, then ClearShimmerTerminal runs before drain.
		runB := &ActiveRunStream{
			RunID:              "run-ghost-b",
			statusText:         DefaultThinkingStatus,
			StatusText:         ui.NewSignal(DefaultThinkingStatus),
			ToolStatus:         ui.NewSignal(""),
			minStatusDwell:     10 * time.Millisecond,
			postBubbleDebounce: 10 * time.Millisecond,
		}
		runB.HandleBubbleDelivered(false, enqueue)
		time.Sleep(25 * time.Millisecond) // debounceTimer has fired and enqueued dispatch
		runB.ClearShimmerTerminal(enqueue)
		drain()
		if got := runB.StatusText.Peek(); got != "" {
			t.Fatalf("ghost Shimmer resurrected after debounceTimer + ClearShimmerTerminal: got %q", got)
		}

		// Case C: ApplyServerStatus queues dispatch, then HandleBubbleDelivered(false) runs before drain.
		runC := &ActiveRunStream{
			RunID:              "run-ghost-c",
			statusText:         DefaultThinkingStatus,
			StatusText:         ui.NewSignal(DefaultThinkingStatus),
			ToolStatus:         ui.NewSignal(""),
			minStatusDwell:     10 * time.Millisecond,
			postBubbleDebounce: 500 * time.Millisecond,
		}
		runC.ApplyServerStatus("正在查资料", enqueue)
		runC.HandleBubbleDelivered(false, enqueue)
		drain()
		if got := runC.StatusText.Peek(); got != "" {
			t.Fatalf("stale ApplyServerStatus dispatch overwrote post-bubble empty state: got %q", got)
		}
		runC.StopTimers()
	})

	// Subtest 2: High-concurrency stress across dwellTimer, debounceTimer, HandleBubbleDelivered,
	// ClearShimmerTerminal, AttachRunStream replacement, and cancelAllRuns under -race.
	t.Run("high_concurrency_timer_and_run_replacement", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/runs/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		})
		app, _, _, uiMu := newV211TestApp(t, mux)
		app.SetShimmerTimingsForTest(3*time.Millisecond, 3*time.Millisecond)

		dispatch := func(fn func()) {
			uiMu.Lock()
			defer uiMu.Unlock()
			fn()
		}

		var prevRuns []*ActiveRunStream
		for round := 0; round < 12; round++ {
			run := app.AttachRunStream("bot-1", fmt.Sprintf("run-stress-%d", round), "u-1", "")
			prevRuns = append(prevRuns, run)

			var wg sync.WaitGroup
			for g := 0; g < 4; g++ {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					for i := 0; i < 15; i++ {
						switch (i + worker) % 4 {
						case 0:
							run.ApplyServerStatus(fmt.Sprintf("状态-%d-%d", worker, i), dispatch)
						case 1:
							run.ApplyServerStatus(fmt.Sprintf("排队状态-%d-%d", worker, i), dispatch)
						case 2:
							run.HandleBubbleDelivered(i%2 == 0, dispatch)
						case 3:
							time.Sleep(time.Millisecond)
						}
					}
				}(g)
			}
			time.Sleep(4 * time.Millisecond)
			if round%3 == 2 {
				app.cancelAllRuns()
			}
			wg.Wait()
			run.ClearShimmerTerminal(dispatch)
		}

		// Cancel remaining streams and wait for every consumeRunStream goroutine to exit cleanly.
		app.cancelAllRuns()
		for _, r := range prevRuns {
			if r.finishedCh != nil {
				<-r.finishedCh
			}
		}

		// Wait beyond timer windows and assert every terminated run stays permanently empty.
		time.Sleep(20 * time.Millisecond)
		for _, r := range prevRuns {
			if got := r.GetStatusText(); got != "" {
				t.Fatalf("terminated run %s retained statusText=%q", r.RunID, got)
			}
			uiMu.Lock()
			sigVal := r.StatusText.Peek()
			uiMu.Unlock()
			if sigVal != "" {
				t.Fatalf("terminated run %s signal resurrected ghost Shimmer=%q", r.RunID, sigVal)
			}
		}
	})
}
