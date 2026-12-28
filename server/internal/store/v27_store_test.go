package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV27_SQLInvariants(t *testing.T) {
	rawV27, err := os.ReadFile("postgres_v27.go")
	if err != nil {
		t.Fatalf("read postgres_v27.go: %v", err)
	}
	srcV27 := string(rawV27)
	if strings.Contains(srcV27, "_, _ =") {
		t.Fatalf("postgres_v27.go must never swallow Exec/Query errors")
	}

	extractFunc := func(src, sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	saveTC := extractFunc(srcV27, "func (s *PostgresStore) SaveMessageTurnContextOnce(")
	for _, needle := range []string{
		"s.InTx(",
		"FROM messages",
		"FROM topic_segments",
		"INSERT INTO message_turn_contexts",
		"ON CONFLICT (message_id) DO NOTHING",
		"WHERE message_id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid",
	} {
		if !strings.Contains(saveTC, needle) {
			t.Fatalf("SaveMessageTurnContextOnce missing %q:\n%s", needle, saveTC)
		}
	}

	listTC := extractFunc(srcV27, "func (s *PostgresStore) ListMessageTurnContextsByIDs(")
	if !strings.Contains(listTC, "WHERE user_id = $1::uuid AND message_id = ANY($2::uuid[])") {
		t.Fatalf("ListMessageTurnContextsByIDs missing user_id isolation:\n%s", listTC)
	}

	updComp := extractFunc(srcV27, "func (s *PostgresStore) UpdateTopicSegmentCompaction(")
	for _, needle := range []string{
		"GREATEST(compacted_through_seq, $3)",
		"compaction_summary = $4",
		"compaction_count = compaction_count + $6",
		"WHERE id = $1::uuid AND user_id = $2::uuid",
	} {
		if !strings.Contains(updComp, needle) {
			t.Fatalf("UpdateTopicSegmentCompaction missing %q:\n%s", needle, updComp)
		}
	}

	updTel := extractFunc(srcV27, "func (s *PostgresStore) UpdateTopicSegmentPromptTelemetry(")
	for _, needle := range []string{
		"last_prompt_input_tokens = $3",
		"last_prompt_est_tokens = $4",
		"last_prompt_was_compacted = $5",
		"WHERE id = $1::uuid AND user_id = $2::uuid",
		"tag.RowsAffected() == 0",
	} {
		if !strings.Contains(updTel, needle) {
			t.Fatalf("UpdateTopicSegmentPromptTelemetry missing %q:\n%s", needle, updTel)
		}
	}

	appendMark := extractFunc(srcV27, "func (s *PostgresStore) AppendTopicSegmentToolClearMark(")
	for _, needle := range []string{
		"s.InTx(",
		"FOR UPDATE",
		"tool_clear_marks = $3::jsonb",
		"GREATEST(tool_outputs_cleared_through, $4)",
		"WHERE id = $1::uuid AND user_id = $2::uuid",
	} {
		if !strings.Contains(appendMark, needle) {
			t.Fatalf("AppendTopicSegmentToolClearMark missing %q:\n%s", needle, appendMark)
		}
	}

	saveSteps := extractFunc(srcV27, "func (s *PostgresStore) SaveMessageToolSteps(")
	for _, needle := range []string{
		"s.InTx(",
		"FROM messages",
		"WHERE id = $1::uuid AND user_id = $2::uuid AND bot_id = $3::uuid",
		"ON CONFLICT (assistant_message_id, step_index) DO UPDATE",
		"NOT (step_index = ANY($4::int[]))",
	} {
		if !strings.Contains(saveSteps, needle) {
			t.Fatalf("SaveMessageToolSteps missing %q:\n%s", needle, saveSteps)
		}
	}

	listSteps := extractFunc(srcV27, "func (s *PostgresStore) ListMessageToolStepsByAssistantIDs(")
	for _, needle := range []string{
		"WHERE user_id = $1::uuid AND bot_id = $2::uuid AND assistant_message_id = ANY($3::uuid[])",
		"ORDER BY assistant_message_id ASC, step_index ASC",
	} {
		if !strings.Contains(listSteps, needle) {
			t.Fatalf("ListMessageToolStepsByAssistantIDs missing %q:\n%s", needle, listSteps)
		}
	}

	pruneSteps := extractFunc(srcV27, "func (s *PostgresStore) PruneOldCompactedToolSteps(")
	for _, needle := range []string{
		"JOIN messages m ON m.id = s.assistant_message_id",
		"JOIN topic_segments ts ON ts.id = m.topic_segment_id",
		"WHERE s.created_at < $1",
		"ts.status = 'closed' OR m.seq <= ts.compacted_through_seq",
		"LIMIT $2",
	} {
		if !strings.Contains(pruneSteps, needle) {
			t.Fatalf("PruneOldCompactedToolSteps missing %q:\n%s", needle, pruneSteps)
		}
	}

	rawPG, err := os.ReadFile("postgres.go")
	if err != nil {
		t.Fatalf("read postgres.go: %v", err)
	}
	if !strings.Contains(string(rawPG), "provider_model_id, api_format, base_url") {
		t.Fatalf("postgres.go modelSelectCols must include api_format")
	}

	rawP2, err := os.ReadFile("postgres_phase2.go")
	if err != nil {
		t.Fatalf("read postgres_phase2.go: %v", err)
	}
	for _, col := range []string{
		"compacted_through_seq",
		"compaction_summary",
		"compaction_state",
		"compaction_count",
		"last_prompt_input_tokens",
		"last_prompt_est_tokens",
		"last_prompt_was_compacted",
		"tool_clear_marks",
	} {
		if !strings.Contains(string(rawP2), col) {
			t.Fatalf("postgres_phase2.go missing V2.7 topic_segments column %q", col)
		}
	}
}

func TestMemoryStore_V27TurnContextsImmutabilityAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	u1 := uuid.NewString()
	u2 := uuid.NewString()
	b1 := uuid.NewString()
	b2 := uuid.NewString()

	segU1, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: b1, UserID: u1, StartSeq: 1, EndSeq: 10, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment u1: %v", err)
	}
	segU2, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: b1, UserID: u2, StartSeq: 1, EndSeq: 10, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment u2: %v", err)
	}
	segID := segU1.ID

	msg1, err := st.CreateMessage(ctx, Message{
		ID: uuid.NewString(), UserID: u1, BotID: b1, Role: protocol.MessageRoleUser, Content: "u1 msg1", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage m1: %v", err)
	}
	msg2, err := st.CreateMessage(ctx, Message{
		ID: uuid.NewString(), UserID: u2, BotID: b1, Role: protocol.MessageRoleUser, Content: "u2 msg2", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage m2: %v", err)
	}
	msg3, err := st.CreateMessage(ctx, Message{
		ID: uuid.NewString(), UserID: u1, BotID: b1, Role: protocol.MessageRoleUser, Content: "u1 msg3", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage m3: %v", err)
	}
	m1 := msg1.ID
	m2 := msg2.ID

	// P1-3: Cross-tenant preemption BEFORE u1 persists m1 MUST be rejected with ErrNotFound!
	if _, _, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID:    m1,
		UserID:       u2,
		BotID:        b1,
		DynamicBlock: "poisoned-by-u2",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when u2 attempts to preempt u1's unpersisted m1, got %v", err)
	}
	// Wrong bot_id or foreign segment_id MUST also be rejected with ErrNotFound.
	if _, _, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID: m1, UserID: u1, BotID: b2,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for wrong bot_id, got %v", err)
	}
	foreignSegID := segU2.ID
	if _, _, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID: m1, UserID: u1, BotID: b1, SegmentID: &foreignSegID,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for foreign segment_id, got %v", err)
	}

	// Owner u1 now writes m1 cleanly (was NOT preempted by u2).
	saved, created, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID:       m1,
		UserID:          u1,
		BotID:           b1,
		SegmentID:       &segID,
		MemoryBlock:     "<hot_memories>first</hot_memories>",
		DynamicBlock:    "<available_capabilities>v1</available_capabilities>",
		AttachmentBlock: "[doc excerpt v1]",
		OnceTags:        []string{"hot_memories", "available_capabilities"},
	})
	if err != nil || !created {
		t.Fatalf("first SaveMessageTurnContextOnce failed: created=%v err=%v", created, err)
	}
	if saved.MemoryBlock != "<hot_memories>first</hot_memories>" || len(saved.OnceTags) != 2 {
		t.Fatalf("unexpected saved turn context: %+v", saved)
	}

	// Second save on same message_id MUST NOT overwrite the immutable first-send snapshot.
	again, created2, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID:       m1,
		UserID:          u1,
		BotID:           b1,
		MemoryBlock:     "<hot_memories>MUTATED</hot_memories>",
		DynamicBlock:    "<available_capabilities>MUTATED</available_capabilities>",
		AttachmentBlock: "[MUTATED]",
		OnceTags:        []string{"mutated"},
	})
	if err != nil || created2 {
		t.Fatalf("second SaveMessageTurnContextOnce should be no-op: created=%v err=%v", created2, err)
	}
	if again.MemoryBlock != saved.MemoryBlock || again.DynamicBlock != saved.DynamicBlock || again.AttachmentBlock != saved.AttachmentBlock {
		t.Fatalf("immutable turn context was overwritten: got %+v want %+v", again, saved)
	}

	// Cross-tenant collision on same message_id must return ErrNotFound and never leak u1's snapshot.
	if _, _, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID: m1,
		UserID:    u2,
		BotID:     b1,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user SaveMessageTurnContextOnce, got %v", err)
	}

	// Second user saves m2; batch lookup strictly isolates by user_id.
	if _, created, err := st.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
		MessageID:    m2,
		UserID:       u2,
		BotID:        b1,
		DynamicBlock: "u2-only",
	}); err != nil || !created {
		t.Fatalf("u2 SaveMessageTurnContextOnce failed: created=%v err=%v", created, err)
	}

	gotU1, err := st.ListMessageTurnContextsByIDs(ctx, u1, []string{m1, m2})
	if err != nil {
		t.Fatalf("ListMessageTurnContextsByIDs u1: %v", err)
	}
	if len(gotU1) != 1 || gotU1[m1].MemoryBlock != "<hot_memories>first</hot_memories>" {
		t.Fatalf("unexpected u1 turn contexts: %+v", gotU1)
	}
	if _, leaked := gotU1[m2]; leaked {
		t.Fatalf("u1 must not see u2's turn context")
	}

	// Transaction rollback preserves state cleanly.
	_ = st.InTx(ctx, func(ctx context.Context, tx Store) error {
		_, _, err := tx.SaveMessageTurnContextOnce(ctx, MessageTurnContext{
			MessageID: msg3.ID, UserID: u1, BotID: b1, DynamicBlock: "rolled-back",
		})
		if err != nil {
			t.Fatalf("tx save: %v", err)
		}
		return errors.New("force rollback")
	})
	gotAfterTx, _ := st.ListMessageTurnContextsByIDs(ctx, u1, []string{m1, msg3.ID})
	if len(gotAfterTx) != 1 {
		t.Fatalf("expected only u1 m1 intact after rolled-back tx, got %d", len(gotAfterTx))
	}
}

func TestMemoryStore_V27TopicSegmentCompactionTelemetryAndClearMarks(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	u2 := uuid.NewString()
	b1 := uuid.NewString()

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: b1, UserID: u1, StartSeq: 1, EndSeq: 20, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	if seg.CompactionState != CompactionStateNormal {
		t.Fatalf("expected default CompactionState=normal, got %q", seg.CompactionState)
	}

	// 1. Checkpoint Compaction update: monotonic compacted_through_seq + count + verify state.
	seg, err = st.UpdateTopicSegmentCompaction(ctx, u1, seg.ID, TopicSegmentCompactionPatch{
		CompactedThroughSeq: 12,
		CompactionSummary:   "summary-v1",
		CompactionState:     CompactionStateVerify,
		IncrementCount:      true,
	})
	if err != nil {
		t.Fatalf("UpdateTopicSegmentCompaction 1: %v", err)
	}
	if seg.CompactedThroughSeq != 12 || seg.CompactionSummary != "summary-v1" || seg.CompactionState != CompactionStateVerify || seg.CompactionCount != 1 {
		t.Fatalf("unexpected segment after compaction 1: %+v", seg)
	}

	// Regressing compacted_through_seq must never move backwards.
	seg, err = st.UpdateTopicSegmentCompaction(ctx, u1, seg.ID, TopicSegmentCompactionPatch{
		CompactedThroughSeq: 5,
		CompactionSummary:   "summary-v1-refined",
		IncrementCount:      false,
	})
	if err != nil {
		t.Fatalf("UpdateTopicSegmentCompaction 2: %v", err)
	}
	if seg.CompactedThroughSeq != 12 || seg.CompactionCount != 1 || seg.CompactionState != CompactionStateVerify {
		t.Fatalf("unexpected segment after compaction 2: %+v", seg)
	}

	// Invalid compaction_state rejected; cross-user rejected.
	if _, err := st.UpdateTopicSegmentCompaction(ctx, u1, seg.ID, TopicSegmentCompactionPatch{CompactionState: "bogus"}); err == nil {
		t.Fatalf("expected error for invalid compaction_state")
	}
	if _, err := st.UpdateTopicSegmentCompaction(ctx, u2, seg.ID, TopicSegmentCompactionPatch{CompactedThroughSeq: 15}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user UpdateTopicSegmentCompaction, got %v", err)
	}

	// 2. Prompt telemetry updates real/est/compacted and transitions state to suspended.
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, u1, seg.ID, 98500, 82000, true, CompactionStateSuspended); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, u2, seg.ID, 100, 100, false, CompactionStateNormal); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user telemetry update, got %v", err)
	}
	fetched, err := st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if fetched.LastPromptInputTokens != 98500 || fetched.LastPromptEstTokens != 82000 || !fetched.LastPromptWasCompacted || fetched.CompactionState != CompactionStateSuspended {
		t.Fatalf("unexpected telemetry fields: %+v", fetched)
	}

	// 3. AppendTopicSegmentToolClearMark keeps latest 32 marks, deduplicates tool_call_id, and raises watermark monotonically.
	baseTime := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 40; i++ {
		err := st.AppendTopicSegmentToolClearMark(ctx, u1, seg.ID, ToolClearMark{
			ToolCallID: fmt.Sprintf("call_%02d", i),
			ToolSeq:    int64(i * 2),
			ClearedAt:  baseTime.Add(time.Duration(i) * time.Second),
		})
		if err != nil {
			t.Fatalf("AppendTopicSegmentToolClearMark %d: %v", i, err)
		}
	}
	// Re-appending a smaller seq must not regress ToolOutputsClearedThrough.
	if err := st.AppendTopicSegmentToolClearMark(ctx, u1, seg.ID, ToolClearMark{
		ToolCallID: "call_10",
		ToolSeq:    5,
		ClearedAt:  baseTime.Add(time.Hour),
	}); err != nil {
		t.Fatalf("AppendTopicSegmentToolClearMark smaller seq: %v", err)
	}
	if err := st.AppendTopicSegmentToolClearMark(ctx, u2, seg.ID, ToolClearMark{ToolCallID: "x", ToolSeq: 999}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user clear mark, got %v", err)
	}

	fetched, err = st.GetTopicSegmentByID(ctx, u1, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID after marks: %v", err)
	}
	if len(fetched.ToolClearMarks) != MaxTopicToolClearMarks {
		t.Fatalf("expected %d marks capped, got %d", MaxTopicToolClearMarks, len(fetched.ToolClearMarks))
	}
	if fetched.ToolClearMarks[len(fetched.ToolClearMarks)-1].ToolCallID != "call_10" {
		t.Fatalf("expected deduplicated call_10 moved to tail, got %s", fetched.ToolClearMarks[len(fetched.ToolClearMarks)-1].ToolCallID)
	}
	if fetched.ToolOutputsClearedThrough != 80 {
		t.Fatalf("expected monotonic ToolOutputsClearedThrough=80, got %d", fetched.ToolOutputsClearedThrough)
	}
}

func TestMemoryStore_V27MessageToolStepsOrderedReplayAndGC(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	u2 := uuid.NewString()
	b1 := uuid.NewString()
	b2 := uuid.NewString()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	openSeg, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: b1, UserID: u1, StartSeq: 1, EndSeq: 10, CompactedThroughSeq: 2, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment open: %v", err)
	}
	closedSeg, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: b1, UserID: u1, StartSeq: 100, EndSeq: 105, Status: TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment closed: %v", err)
	}

	// seq 1: old + compacted in openSeg (ELIGIBLE for 90d GC)
	msgOldCompacted, err := st.CreateMessage(ctx, Message{
		BotID: b1, UserID: u1, Role: protocol.MessageRoleAssistant, Content: "old compacted",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &openSeg.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage 1: %v", err)
	}
	// seq 2: recent + compacted in openSeg (NOT eligible: newer than 90d)
	msgRecentCompacted, err := st.CreateMessage(ctx, Message{
		BotID: b1, UserID: u1, Role: protocol.MessageRoleAssistant, Content: "recent compacted",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &openSeg.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage 2: %v", err)
	}
	// seq 3: old + uncompacted in openSeg (NOT eligible: seq 3 > compacted_through_seq 2)
	msgOldActive, err := st.CreateMessage(ctx, Message{
		BotID: b1, UserID: u1, Role: protocol.MessageRoleAssistant, Content: "old active",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &openSeg.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage 3: %v", err)
	}
	// seq 4: old + in closedSeg (ELIGIBLE for 90d GC)
	msgOldClosed, err := st.CreateMessage(ctx, Message{
		BotID: b1, UserID: u1, Role: protocol.MessageRoleAssistant, Content: "old closed",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &closedSeg.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage 4: %v", err)
	}

	oldTS := now.Add(-120 * 24 * time.Hour)
	recentTS := now.Add(-10 * 24 * time.Hour)

	// Save out-of-order steps and verify ordered replay (step_index ASC) + idempotent overwrite.
	if err := st.SaveMessageToolSteps(ctx, u1, b1, msgOldActive.ID, []MessageToolStep{
		{
			StepIndex:     2,
			AssistantText: "step 2",
			ToolCalls:     []PersistedToolCall{{ID: "c2", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.test"}`)}},
			ToolResults:   []PersistedToolResult{{ToolCallID: "c2", ToolName: "web_fetch", Content: "ok2", ToolSeq: 2}},
			CreatedAt:     oldTS,
		},
		{
			StepIndex:     1,
			AssistantText: "step 1",
			ToolCalls:     []PersistedToolCall{{ID: "c1", Name: "web_search", Arguments: json.RawMessage(`{"q":"fairy"}`)}},
			ToolResults:   []PersistedToolResult{{ToolCallID: "c1", ToolName: "web_search", Content: "ok1", ToolSeq: 1}},
			CreatedAt:     oldTS,
		},
		{
			StepIndex:     3,
			AssistantText: "stale step 3",
			CreatedAt:     oldTS,
		},
	}); err != nil {
		t.Fatalf("SaveMessageToolSteps initial: %v", err)
	}

	// Overwriting with only steps 1 and 2 must update step 1 and remove stale step 3.
	if err := st.SaveMessageToolSteps(ctx, u1, b1, msgOldActive.ID, []MessageToolStep{
		{
			StepIndex:     2,
			AssistantText: "step 2",
			ToolCalls:     []PersistedToolCall{{ID: "c2", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.test"}`)}},
			ToolResults:   []PersistedToolResult{{ToolCallID: "c2", ToolName: "web_fetch", Content: "ok2", ToolSeq: 2}},
			CreatedAt:     oldTS,
		},
		{
			StepIndex:     1,
			AssistantText: "step 1 updated",
			ToolCalls:     []PersistedToolCall{{ID: "c1", Name: "web_search", Arguments: json.RawMessage(`{"q":"fairy"}`)}},
			ToolResults:   []PersistedToolResult{{ToolCallID: "c1", ToolName: "web_search", Content: "ok1-v2", ToolSeq: 1}},
			CreatedAt:     oldTS,
		},
	}); err != nil {
		t.Fatalf("SaveMessageToolSteps overwrite: %v", err)
	}

	// Cross-user and cross-bot writes must fail with ErrNotFound.
	if err := st.SaveMessageToolSteps(ctx, u2, b1, msgOldActive.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user SaveMessageToolSteps, got %v", err)
	}
	if err := st.SaveMessageToolSteps(ctx, u1, b2, msgOldActive.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-bot SaveMessageToolSteps, got %v", err)
	}

	// Save steps for the other 3 messages for GC testing.
	for _, tc := range []struct {
		msgID string
		ts    time.Time
	}{
		{msgOldCompacted.ID, oldTS},
		{msgRecentCompacted.ID, recentTS},
		{msgOldClosed.ID, oldTS.Add(time.Minute)},
	} {
		if err := st.SaveMessageToolSteps(ctx, u1, b1, tc.msgID, []MessageToolStep{
			{StepIndex: 1, AssistantText: "t", CreatedAt: tc.ts},
		}); err != nil {
			t.Fatalf("SaveMessageToolSteps %s: %v", tc.msgID, err)
		}
	}

	// Replay verifies strict ascending step_index order and tenant isolation.
	replayed, err := st.ListMessageToolStepsByAssistantIDs(ctx, u1, b1, []string{msgOldActive.ID})
	if err != nil {
		t.Fatalf("ListMessageToolStepsByAssistantIDs: %v", err)
	}
	steps := replayed[msgOldActive.ID]
	if len(steps) != 2 || steps[0].StepIndex != 1 || steps[0].AssistantText != "step 1 updated" || steps[1].StepIndex != 2 {
		t.Fatalf("unexpected ordered steps: %+v", steps)
	}
	otherUserSteps, err := st.ListMessageToolStepsByAssistantIDs(ctx, u2, b1, []string{msgOldActive.ID})
	if err != nil || len(otherUserSteps) != 0 {
		t.Fatalf("cross-user step lookup must return empty map, got %+v err=%v", otherUserSteps, err)
	}

	// 90-day GC: only msgOldCompacted and msgOldClosed are eligible (2 rows total).
	cutoff := now.Add(-90 * 24 * time.Hour)
	pruned1, err := st.PruneOldCompactedToolSteps(ctx, cutoff, 1)
	if err != nil || pruned1 != 1 {
		t.Fatalf("expected bounded GC limit=1 to prune 1 row, got pruned=%d err=%v", pruned1, err)
	}
	pruned2, err := st.PruneOldCompactedToolSteps(ctx, cutoff, 10)
	if err != nil || pruned2 != 1 {
		t.Fatalf("expected second GC pass to prune remaining 1 eligible row, got pruned=%d err=%v", pruned2, err)
	}
	pruned3, err := st.PruneOldCompactedToolSteps(ctx, cutoff, 10)
	if err != nil || pruned3 != 0 {
		t.Fatalf("expected third GC pass to prune 0 rows, got pruned=%d err=%v", pruned3, err)
	}

	// Verify msgOldActive (uncompacted) and msgRecentCompacted (recent) survived, while old compacted/closed were pruned.
	remaining, err := st.ListMessageToolStepsByAssistantIDs(ctx, u1, b1, []string{
		msgOldCompacted.ID, msgRecentCompacted.ID, msgOldActive.ID, msgOldClosed.ID,
	})
	if err != nil {
		t.Fatalf("ListMessageToolStepsByAssistantIDs after GC: %v", err)
	}
	if len(remaining[msgOldCompacted.ID]) != 0 || len(remaining[msgOldClosed.ID]) != 0 {
		t.Fatalf("expected old compacted/closed steps pruned, got %+v", remaining)
	}
	if len(remaining[msgRecentCompacted.ID]) != 1 || len(remaining[msgOldActive.ID]) != 2 {
		t.Fatalf("expected recent compacted and old active steps preserved, got %+v", remaining)
	}
}

func TestMemoryStore_V27ModelsAPIFormat(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	m1, err := st.CreateModel(ctx, Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-5",
		DisplayName:     "GPT-5",
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel default api_format: %v", err)
	}
	if m1.APIFormat != string(protocol.ModelAPIFormatAuto) || m1.ToDTO().APIFormat != string(protocol.ModelAPIFormatAuto) {
		t.Fatalf("expected default api_format=auto, got model=%q dto=%q", m1.APIFormat, m1.ToDTO().APIFormat)
	}

	m1.APIFormat = string(protocol.ModelAPIFormatOpenAIResponses)
	updated, err := st.UpdateModel(ctx, m1)
	if err != nil {
		t.Fatalf("UpdateModel api_format: %v", err)
	}
	if updated.APIFormat != string(protocol.ModelAPIFormatOpenAIResponses) || updated.ToDTO().APIFormat != string(protocol.ModelAPIFormatOpenAIResponses) {
		t.Fatalf("expected updated api_format=openai_responses, got %q", updated.APIFormat)
	}
}
