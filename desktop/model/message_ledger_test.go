package model

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMessageLedgerVanishGuardAndStreamProtection(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	l := NewMessageLedger()
	l.SetNowFunc(func() time.Time { return now })

	var guardedIDs []string
	l.SetOnVanishGuarded(func(_ string, ids []string) {
		guardedIDs = append(guardedIDs, ids...)
	})

	// 1. Live write at T+10s while a stale HTTP fetch started at T+5s.
	fetchStartedAt := now.Add(5 * time.Second)
	now = now.Add(10 * time.Second)

	userMsg := protocol.MessageDTO{ID: "u-2", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleUser, Content: "hello"}
	asstMsg := protocol.MessageDTO{ID: "a-2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, Content: ""}
	l.ApplyLiveWrite("bot-1", userMsg, asstMsg)
	l.SetStreamingMessage("bot-1", "a-2")
	l.ApplyStreamDelta("bot-1", "a-2", "流式正文已经输出很长一段内容")

	// Stale HTTP snapshot only has seq 1 + an older empty version of a-2 with an approval card.
	staleSnapshot := []protocol.MessageDTO{
		{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "older"},
		{
			ID: "a-2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant,
			Status:  protocol.MessageStatusStreaming,
			Content: "流式", // shorter stale content!
			Approvals: []protocol.ToolApprovalDTO{
				{ID: "ap-1", Status: protocol.ToolApprovalPending},
			},
		},
	}

	merged, vanished := l.ApplyAuthoritativeFetch("bot-1", staleSnapshot, fetchStartedAt, "u-2", "a-2", "流式正文已经输出很长一段内容")
	if len(vanished) != 1 || vanished[0] != "u-2" {
		t.Fatalf("expected VanishGuard to preserve u-2, got vanished=%v", vanished)
	}
	if len(guardedIDs) != 1 || guardedIDs[0] != "u-2" {
		t.Fatalf("expected OnVanishGuarded callback for u-2, got %v", guardedIDs)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 messages (u-1, u-2, a-2), got %d", len(merged))
	}
	// Streaming message content MUST NOT be truncated by stale snapshot, while approval metadata MUST merge!
	var gotAsst *protocol.MessageDTO
	for i := range merged {
		if merged[i].ID == "a-2" {
			gotAsst = &merged[i]
		}
	}
	if gotAsst == nil {
		t.Fatal("a-2 missing from merged result")
	}
	if gotAsst.Content != "流式正文已经输出很长一段内容" {
		t.Fatalf("streaming content was clobbered: got %q", gotAsst.Content)
	}
	if len(gotAsst.Approvals) != 1 || gotAsst.Approvals[0].ID != "ap-1" {
		t.Fatalf("expected non-text approval metadata to merge, got %+v", gotAsst.Approvals)
	}
}

func TestMessageLedgerVouchersAllowExplicitDeletionAndPreventResurrection(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	l := NewMessageLedger()
	l.SetNowFunc(func() time.Time { return now })

	var vanishCount int
	l.SetOnVanishGuarded(func(_ string, _ []string) { vanishCount++ })

	l.ApplyLiveWrite("bot-1",
		protocol.MessageDTO{ID: "u-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi"},
		protocol.MessageDTO{ID: "a-ghost", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming},
	)

	fetchBeforeTombstone := now.Add(1 * time.Second)
	now = now.Add(2 * time.Second)
	l.MarkTombstone("bot-1", "a-ghost")

	// Stale snapshot taken before tombstone still contains a-ghost -> must NOT resurrect it!
	merged, vanished := l.ApplyAuthoritativeFetch("bot-1", []protocol.MessageDTO{
		{ID: "u-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "hi"},
		{ID: "a-ghost", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusFailed},
	}, fetchBeforeTombstone, "", "", "")

	if len(vanished) != 0 || vanishCount != 0 {
		t.Fatalf("tombstoned message must not trigger VanishGuard: vanished=%v count=%d", vanished, vanishCount)
	}
	for _, m := range merged {
		if m.ID == "a-ghost" {
			t.Fatal("tombstoned a-ghost resurrected from stale snapshot")
		}
	}
}

func TestMessageLedgerConcurrentRaceStress(t *testing.T) {
	l := NewMessageLedger()
	l.ApplyLiveWrite("bot-race",
		protocol.MessageDTO{ID: "u-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "go"},
		protocol.MessageDTO{ID: "a-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming},
	)
	l.SetStreamingMessage("bot-race", "a-1")

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		txt := ""
		for i := 0; i < 60; i++ {
			txt += fmt.Sprintf("chunk-%d ", i)
			l.ApplyStreamDelta("bot-race", "a-1", txt)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			l.ApplyAuthoritativeFetch("bot-race", []protocol.MessageDTO{
				{ID: "u-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "go"},
				{ID: "a-1", Seq: 2, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, Content: "short"},
			}, time.Now().Add(-time.Second), "u-1", "a-1", "")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			_, _ = l.PatchMessage("bot-race", "a-1", func(m *protocol.MessageDTO) bool {
				m.TodoItems = []protocol.TodoItemDTO{{ID: "t1", Title: "step", Status: protocol.TodoStatusInProgress}}
				return true
			})
		}
	}()
	wg.Wait()

	snap := l.Snapshot("bot-race")
	if len(snap) != 2 {
		t.Fatalf("expected 2 messages after concurrent stress, got %d", len(snap))
	}
	if len(snap[1].Content) < len("chunk-0 ") {
		t.Fatalf("streaming content unexpectedly truncated under concurrency: %q", snap[1].Content)
	}
}

func TestRunFinishedReasonResetIsolation(t *testing.T) {
	app := NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })

	runID := "run-stale-1"
	app.upsertBotLocal(protocol.BotDTO{
		ID:                 "bot-1",
		Name:               "助手A",
		ActiveRunID:        &runID,
		LastMessagePreview: "保留原预览",
	})

	var notifyCount atomic.Int32
	app.OnRunFinishedNotify = func(_, _, _ string) {
		notifyCount.Add(1)
	}

	// 1. reason == "reset" clears ActiveRunID but MUST NOT trigger notification or clobber preview.
	resetRaw, _ := json.Marshal(protocol.RunFinishedEventData{
		BotID:   "bot-1",
		RunID:   runID,
		Status:  protocol.MessageStatusCompleted,
		Reason:  protocol.RunFinishedReasonReset,
		Preview: "不应覆盖",
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event: protocol.UserEventRunFinished,
	}, resetRaw)

	bot := app.findBot("bot-1")
	if bot == nil {
		t.Fatal("bot-1 not found")
	}
	if bot.ActiveRunID != nil {
		t.Fatalf("expected ActiveRunID to be cleared on reset, got %v", *bot.ActiveRunID)
	}
	if bot.LastMessagePreview != "保留原预览" {
		t.Fatalf("reset must not overwrite preview, got %q", bot.LastMessagePreview)
	}
	if notifyCount.Load() != 0 {
		t.Fatalf("reset must not fire completion notification, got %d", notifyCount.Load())
	}

	// 2. reason == "completed" DOES trigger notification and updates preview.
	doneRaw, _ := json.Marshal(protocol.RunFinishedEventData{
		BotID:   "bot-1",
		RunID:   "run-real-2",
		Status:  protocol.MessageStatusCompleted,
		Reason:  protocol.RunFinishedReasonCompleted,
		Preview: "真实完成的回复",
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event: protocol.UserEventRunFinished,
	}, doneRaw)

	if notifyCount.Load() != 1 {
		t.Fatalf("expected completed run to fire 1 notification, got %d", notifyCount.Load())
	}
	if got := app.findBot("bot-1").LastMessagePreview; got != "真实完成的回复" {
		t.Fatalf("expected preview updated on completed run, got %q", got)
	}
}

func TestMessageLedgerClearedOnLogout(t *testing.T) {
	app := NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()

	app.ledger.ApplyLiveWrite("bot-secret", protocol.MessageDTO{
		ID:      "m-secret",
		BotID:   "bot-secret",
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "Account A private message",
	})
	if len(app.ledger.Snapshot("bot-secret")) != 1 {
		t.Fatalf("expected seeded message in ledger")
	}

	app.Logout(context.Background(), false)

	if snap := app.ledger.Snapshot("bot-secret"); len(snap) != 0 {
		t.Fatalf("expected MessageLedger wiped on Logout, still had %d messages", len(snap))
	}
}
