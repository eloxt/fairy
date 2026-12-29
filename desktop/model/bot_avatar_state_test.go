package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestBotAvatarState_ProbeC_CrossBotWaitingUserLifecycleAndAccountSwitch(t *testing.T) {
	app := NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	app.setCachedUserID("user-A")
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-uncached", Name: "Uncached Bot", AvatarIcon: "clover", AvatarColor: "sky"},
		{ID: "bot-cached", Name: "Cached Bot", AvatarIcon: "flower", AvatarColor: "emerald"},
		{ID: "bot-keep", Name: "Keep Bot", AvatarIcon: "gem", AvatarColor: "violet"},
	})

	// Scenario 1: Background bot with NO cached messages receives Pending question -> Answered terminal.
	app.UpsertQuestionLocal("bot-uncached", "msg-q1", protocol.ToolQuestionDTO{
		ID:        "q-1",
		BotID:     "bot-uncached",
		MessageID: "msg-q1",
		Status:    protocol.ToolQuestionPending,
	})
	if !app.BotWaitingUserIDs.Peek()["bot-uncached"] {
		t.Fatalf("Probe C-1: expected WaitingUser=true for uncached bot on Pending question")
	}
	app.UpsertQuestionLocal("bot-uncached", "msg-q1", protocol.ToolQuestionDTO{
		ID:        "q-1",
		BotID:     "bot-uncached",
		MessageID: "msg-q1",
		Status:    protocol.ToolQuestionAnswered,
	})
	if app.BotWaitingUserIDs.Peek()["bot-uncached"] {
		t.Fatalf("Probe C-1: expected WaitingUser=false for uncached bot after Answered question")
	}

	// Also verify Canceled / Expired terminal release for uncached bot.
	app.UpsertQuestionLocal("bot-uncached", "msg-q2", protocol.ToolQuestionDTO{
		ID:        "q-2",
		BotID:     "bot-uncached",
		MessageID: "msg-q2",
		Status:    protocol.ToolQuestionPending,
	})
	app.UpsertQuestionLocal("bot-uncached", "msg-q2", protocol.ToolQuestionDTO{
		ID:        "q-2",
		BotID:     "bot-uncached",
		MessageID: "msg-q2",
		Status:    protocol.ToolQuestionExpired,
	})
	if app.BotWaitingUserIDs.Peek()["bot-uncached"] {
		t.Fatalf("Probe C-1: expected WaitingUser=false for uncached bot after Expired question")
	}

	// Scenario 2: Bot WITH existing cached messages [msg-old] receives out-of-order Pending approval for uncached msg-new.
	app.mu.Lock()
	app.cachedBotMessages["bot-cached"] = []protocol.MessageDTO{
		{ID: "msg-old", BotID: "bot-cached", Role: protocol.MessageRoleAssistant, Content: "old reply"},
	}
	app.mu.Unlock()
	app.UpsertApprovalLocal("bot-cached", "msg-new-uncached", protocol.ToolApprovalDTO{
		ID:        "ap-1",
		BotID:     "bot-cached",
		MessageID: "msg-new-uncached",
		Status:    protocol.ToolApprovalPending,
	})
	if !app.BotWaitingUserIDs.Peek()["bot-cached"] {
		t.Fatalf("Probe C-2: out-of-order Pending approval for uncached message was clobbered to false by stale cache")
	}
	// Terminal transition clears WaitingUser once no pending items remain.
	app.UpsertApprovalLocal("bot-cached", "msg-new-uncached", protocol.ToolApprovalDTO{
		ID:        "ap-1",
		BotID:     "bot-cached",
		MessageID: "msg-new-uncached",
		Status:    protocol.ToolApprovalSucceeded,
	})
	if app.BotWaitingUserIDs.Peek()["bot-cached"] {
		t.Fatalf("Probe C-2: expected WaitingUser=false after out-of-order approval reached terminal Succeeded")
	}

	// Scenario 3a: Deleting a bot clears its WaitingUser & Feedback without touching sibling bots.
	app.SetBotWaitingUser("bot-cached", true)
	app.TriggerBotFeedback("bot-cached", BotFeedbackCompleted)
	app.SetBotWaitingUser("bot-keep", true)
	app.TriggerBotFeedback("bot-keep", BotFeedbackError)

	app.removeBotLocal(context.Background(), "bot-cached")
	if app.BotWaitingUserIDs.Peek()["bot-cached"] {
		t.Fatalf("Probe C-3a: removeBotLocal leaked WaitingUser for deleted bot")
	}
	if _, ok := app.BotFeedback.Peek()["bot-cached"]; ok {
		t.Fatalf("Probe C-3a: removeBotLocal leaked BotFeedback for deleted bot")
	}
	if !app.BotWaitingUserIDs.Peek()["bot-keep"] {
		t.Fatalf("Probe C-3a: removeBotLocal clobbered sibling bot WaitingUser")
	}
	if _, ok := app.BotFeedback.Peek()["bot-keep"]; !ok {
		t.Fatalf("Probe C-3a: removeBotLocal clobbered sibling bot BotFeedback")
	}

	// Scenario 3b: Account switch via BootstrapAndSync (sync.go) wipes ALL WaitingUser & BotFeedback state.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"user": map[string]any{"id": "user-B", "email": "b@example.com", "display_name": "User B"},
				"bots": []map[string]any{
					{"id": "bot-b1", "name": "B Bot", "avatar_icon": "clover", "avatar_color": "graphite"},
				},
				"change_seq": 1,
			},
		})
	}))
	defer srv.Close()
	app.Client = NewClient(srv.URL, "dev-probe-c", nil, srv.Client())
	if err := app.BootstrapAndSync(context.Background()); err != nil {
		t.Fatalf("BootstrapAndSync user-B: %v", err)
	}
	if len(app.BotWaitingUserIDs.Peek()) != 0 {
		t.Fatalf("Probe C-3b: account switch via BootstrapAndSync leaked BotWaitingUserIDs: %+v", app.BotWaitingUserIDs.Peek())
	}
	if len(app.BotFeedback.Peek()) != 0 {
		t.Fatalf("Probe C-3b: account switch via BootstrapAndSync leaked BotFeedback: %+v", app.BotFeedback.Peek())
	}

	// Scenario 3c: Account switch via applyAuthenticatedUser also wipes ALL WaitingUser & BotFeedback state.
	app.SetBotWaitingUser("bot-b1", true)
	app.TriggerBotFeedback("bot-b1", BotFeedbackCompleted)
	if err := app.applyAuthenticatedUser(context.Background(), protocol.UserDTO{ID: "user-C", Email: "c@example.com"}, app.currentAuthGen()); err != nil {
		t.Fatalf("applyAuthenticatedUser user-C: %v", err)
	}
	if len(app.BotWaitingUserIDs.Peek()) != 0 {
		t.Fatalf("Probe C-3c: applyAuthenticatedUser account switch leaked BotWaitingUserIDs: %+v", app.BotWaitingUserIDs.Peek())
	}
	if len(app.BotFeedback.Peek()) != 0 {
		t.Fatalf("Probe C-3c: applyAuthenticatedUser account switch leaked BotFeedback: %+v", app.BotFeedback.Peek())
	}

	// Scenario 3d: Logout also wipes ALL WaitingUser & BotFeedback state.
	app.SetBotWaitingUser("bot-b1", true)
	app.TriggerBotFeedback("bot-b1", BotFeedbackError)
	app.Logout(context.Background(), false)
	if len(app.BotWaitingUserIDs.Peek()) != 0 {
		t.Fatalf("Probe C-3d: Logout leaked BotWaitingUserIDs: %+v", app.BotWaitingUserIDs.Peek())
	}
	if len(app.BotFeedback.Peek()) != 0 {
		t.Fatalf("Probe C-3d: Logout leaked BotFeedback: %+v", app.BotFeedback.Peek())
	}
}

func TestBotAvatarState_RecordToolAsyncDispatchReadsLatestCount(t *testing.T) {
	run := &ActiveRunStream{
		BotID:           "bot-race",
		RunID:           "run-race",
		StatusText:      ui.NewSignal("思考中…"),
		ToolStatus:      ui.NewSignal(""),
		ActiveToolCalls: ui.NewSignal(0),
	}

	var queue []func()
	enqueue := func(fn func()) {
		queue = append(queue, fn)
	}

	// Tool starts then ends before UI loop drains either dispatch callback.
	run.RecordToolStart("call-1", enqueue)
	run.RecordToolEnd("call-1", enqueue)
	if len(queue) != 2 {
		t.Fatalf("expected 2 queued UI dispatches, got %d", len(queue))
	}

	// Even if callbacks drain in reverse order, reading live ActiveToolCallCount() prevents stale overwrite to 1.
	queue[1]()
	queue[0]()
	if got := run.ActiveToolCalls.Peek(); got != 0 {
		t.Fatalf("P2-7 regression: stale async dispatch overwrote ActiveToolCalls to %d, want 0", got)
	}
	if run.StatusText.Peek() != "思考中…" || run.ToolStatus.Peek() != "" {
		t.Fatalf("V2.11 AC #13 violation: StatusText=%q ToolStatus=%q", run.StatusText.Peek(), run.ToolStatus.Peek())
	}
}

func TestLocalStore_CachedSchedulesNormalizesLegacyBotAvatarIcon(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fairy_v217_sched.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	legacy := protocol.ListSchedulesResponse{
		Active: []protocol.ScheduleDTO{
			{ID: "sc-1", UserID: "u-1", BotID: "b-1", BotName: "Coder", BotAvatarIcon: "terminal", BotAvatarColor: "sky", Title: "Daily", Status: protocol.ScheduleStatusActive},
		},
		Paused: []protocol.ScheduleDTO{
			{ID: "sc-2", UserID: "u-1", BotID: "b-2", BotName: "Fairy", BotAvatarIcon: "spark", BotAvatarColor: "graphite", Title: "Weekly", Status: protocol.ScheduleStatusPaused},
		},
		Completed: []protocol.ScheduleDTO{
			{ID: "sc-3", UserID: "u-1", BotID: "b-3", BotName: "Reader", BotAvatarIcon: "book", BotAvatarColor: "amber", Title: "Once", Status: protocol.ScheduleStatusCompleted},
		},
	}
	if err := st.ReplaceSchedules("u-1", legacy); err != nil {
		t.Fatalf("ReplaceSchedules: %v", err)
	}

	got, err := st.ListSchedules("u-1")
	if err != nil {
		t.Fatalf("ListSchedules: %v", err)
	}
	if len(got.Active) != 1 || got.Active[0].BotAvatarIcon != "square" {
		t.Fatalf("expected Active schedule legacy 'terminal' normalized to 'square', got %+v", got.Active)
	}
	if len(got.Paused) != 1 || got.Paused[0].BotAvatarIcon != "clover" {
		t.Fatalf("expected Paused schedule legacy 'spark' normalized to 'clover', got %+v", got.Paused)
	}
	if len(got.Completed) != 1 || got.Completed[0].BotAvatarIcon != "teardrop" {
		t.Fatalf("expected Completed schedule legacy 'book' normalized to 'teardrop', got %+v", got.Completed)
	}
}

func TestBotAvatarState_P1_R2_1_UpsertQuestionLocalPatchesSQLiteAndSyncsWaitingUser(t *testing.T) {
	// 1. Unopened background bot after restart (cachedBotMessages empty) with Pending question in SQLite:
	//    verify Answered, Canceled, and Expired each patch SQLite AND clear BotWaitingUserIDs[botID].
	for _, terminalStatus := range []protocol.ToolQuestionStatus{
		protocol.ToolQuestionAnswered,
		protocol.ToolQuestionCanceled,
		protocol.ToolQuestionExpired,
	} {
		t.Run("Single_"+string(terminalStatus), func(t *testing.T) {
			st, err := OpenLocalStore(filepath.Join(t.TempDir(), "fairy_q_single.db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			defer st.Close()

			const uid = "user-sqlite-1"
			const botID = "bot-bg-1"
			const msgID = "msg-q-single"
			const qID = "q-single-1"

			if err := st.UpsertMessages(uid, []protocol.MessageDTO{{
				ID:      msgID,
				BotID:   botID,
				Seq:     1,
				Role:    protocol.MessageRoleAssistant,
				Content: "请选择方案",
				Status:  protocol.MessageStatusAwaitingQuestion,
				Questions: []protocol.ToolQuestionDTO{{
					ID:        qID,
					BotID:     botID,
					MessageID: msgID,
					Status:    protocol.ToolQuestionPending,
				}},
			}}); err != nil {
				t.Fatalf("seed SQLite message: %v", err)
			}

			// Simulate fresh post-restart AppState where cachedBotMessages[botID] is empty.
			app := NewAppState(st, nil, nil)
			app.SetDispatch(func(fn func()) { fn() })
			app.setCachedUserID(uid)
			app.SetBotWaitingUser(botID, true)

			app.UpsertQuestionLocal(botID, msgID, protocol.ToolQuestionDTO{
				ID:        qID,
				BotID:     botID,
				MessageID: msgID,
				Status:    terminalStatus,
			})

			if app.BotWaitingUserIDs.Peek()[botID] {
				t.Fatalf("P1-R2-1: expected BotWaitingUserIDs[%q]=false after %s, still true", botID, terminalStatus)
			}
			persisted, err := st.ListMessages(uid, botID, 20)
			if err != nil || len(persisted) != 1 || len(persisted[0].Questions) != 1 {
				t.Fatalf("expected 1 persisted message with 1 question, got msgs=%+v err=%v", persisted, err)
			}
			if persisted[0].Questions[0].Status != terminalStatus {
				t.Fatalf("P1-R2-1: SQLite question status not persisted: got %s, want %s", persisted[0].Questions[0].Status, terminalStatus)
			}
		})
	}

	// 2. Unopened background bot with 2 Pending questions in SQLite:
	//    resolving #1 keeps WaitingUser=true; resolving #2 clears WaitingUser=false.
	t.Run("TwoPendingQuestions", func(t *testing.T) {
		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "fairy_q_two.db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		defer st.Close()

		const uid = "user-sqlite-2"
		const botID = "bot-bg-2"
		if err := st.UpsertMessages(uid, []protocol.MessageDTO{
			{
				ID:      "msg-q1",
				BotID:   botID,
				Seq:     1,
				Role:    protocol.MessageRoleAssistant,
				Content: "问题一",
				Status:  protocol.MessageStatusAwaitingQuestion,
				Questions: []protocol.ToolQuestionDTO{{
					ID:        "q-1",
					BotID:     botID,
					MessageID: "msg-q1",
					Status:    protocol.ToolQuestionPending,
				}},
			},
			{
				ID:      "msg-q2",
				BotID:   botID,
				Seq:     2,
				Role:    protocol.MessageRoleAssistant,
				Content: "问题二",
				Status:  protocol.MessageStatusAwaitingQuestion,
				Questions: []protocol.ToolQuestionDTO{{
					ID:        "q-2",
					BotID:     botID,
					MessageID: "msg-q2",
					Status:    protocol.ToolQuestionPending,
				}},
			},
		}); err != nil {
			t.Fatalf("seed 2 SQLite messages: %v", err)
		}

		app := NewAppState(st, nil, nil)
		app.SetDispatch(func(fn func()) { fn() })
		app.setCachedUserID(uid)
		app.SetBotWaitingUser(botID, true)

		// Resolve first question -> second question is still Pending -> must stay true.
		app.UpsertQuestionLocal(botID, "msg-q1", protocol.ToolQuestionDTO{
			ID:        "q-1",
			BotID:     botID,
			MessageID: "msg-q1",
			Status:    protocol.ToolQuestionAnswered,
		})
		if !app.BotWaitingUserIDs.Peek()[botID] {
			t.Fatalf("P1-R2-1: expected WaitingUser=true while 2nd SQLite question is still Pending")
		}

		// Resolve second question -> both terminal in SQLite -> must revert to false.
		app.UpsertQuestionLocal(botID, "msg-q2", protocol.ToolQuestionDTO{
			ID:        "q-2",
			BotID:     botID,
			MessageID: "msg-q2",
			Status:    protocol.ToolQuestionCanceled,
		})
		if app.BotWaitingUserIDs.Peek()[botID] {
			t.Fatalf("P1-R2-1: expected WaitingUser=false after both SQLite questions resolved")
		}

		persisted, err := st.ListMessages(uid, botID, 20)
		if err != nil || len(persisted) != 2 {
			t.Fatalf("expected 2 persisted messages, got %+v err=%v", persisted, err)
		}
		if HasPendingUserInteraction(persisted) {
			t.Fatalf("P1-R2-1: SQLite still reports pending interaction after resolving both: %+v", persisted)
		}
	})

	// 3. Out-of-order Pending question arriving BEFORE its message is written to SQLite
	//    (even when SQLite already holds older non-pending messages) MUST preserve WaitingUser=true.
	t.Run("OutOfOrderPendingNotInSQLiteYet", func(t *testing.T) {
		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "fairy_q_ooo.db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		defer st.Close()

		const uid = "user-sqlite-3"
		const botID = "bot-bg-3"
		if err := st.UpsertMessages(uid, []protocol.MessageDTO{{
			ID:      "msg-old-1",
			BotID:   botID,
			Seq:     1,
			Role:    protocol.MessageRoleAssistant,
			Content: "旧消息",
			Status:  protocol.MessageStatusCompleted,
		}}); err != nil {
			t.Fatalf("seed old SQLite message: %v", err)
		}

		app := NewAppState(st, nil, nil)
		app.SetDispatch(func(fn func()) { fn() })
		app.setCachedUserID(uid)

		app.UpsertQuestionLocal(botID, "msg-brand-new", protocol.ToolQuestionDTO{
			ID:        "q-ooo-1",
			BotID:     botID,
			MessageID: "msg-brand-new",
			Status:    protocol.ToolQuestionPending,
		})
		if !app.BotWaitingUserIDs.Peek()[botID] {
			t.Fatalf("P1-R2-1: out-of-order Pending question for uncached SQLite message was clobbered to false")
		}

		// Terminal event for that uncached message syncs cleanly back to false against SQLite history.
		app.UpsertQuestionLocal(botID, "msg-brand-new", protocol.ToolQuestionDTO{
			ID:        "q-ooo-1",
			BotID:     botID,
			MessageID: "msg-brand-new",
			Status:    protocol.ToolQuestionExpired,
		})
		if app.BotWaitingUserIDs.Peek()[botID] {
			t.Fatalf("P1-R2-1: expected WaitingUser=false after out-of-order question expired")
		}
	})
}
