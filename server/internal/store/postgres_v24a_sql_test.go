package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV24A_SQLInvariants(t *testing.T) {
	rawV24, err := os.ReadFile("postgres_v24a.go")
	if err != nil {
		t.Fatalf("read postgres_v24a.go: %v", err)
	}
	srcV24 := string(rawV24)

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

	// UpdateTopicSegmentToolState must run in a transaction with FOR UPDATE and keep tool_outputs_cleared_through monotonic.
	segBody := extractFunc(srcV24, "func (s *PostgresStore) UpdateTopicSegmentToolState(")
	if !strings.Contains(segBody, "s.InTx(") ||
		!strings.Contains(segBody, "FOR UPDATE") ||
		!strings.Contains(segBody, "loaded_tools = $3::jsonb") ||
		!strings.Contains(segBody, "GREATEST(tool_outputs_cleared_through, $4)") {
		t.Fatalf("UpdateTopicSegmentToolState missing transactional/monotonic SQL invariants:\n%s", segBody)
	}

	// AppendMessageToolTraces must update both tool_traces and citations JSONB columns scoped by user & bot.
	msgBody := extractFunc(srcV24, "func (s *PostgresStore) AppendMessageToolTraces(")
	if !strings.Contains(msgBody, "tool_traces = $4::jsonb") ||
		!strings.Contains(msgBody, "citations = $5::jsonb") ||
		!strings.Contains(msgBody, "user_id = $2::uuid AND bot_id = $3::uuid") {
		t.Fatalf("AppendMessageToolTraces missing expected SQL invariants:\n%s", msgBody)
	}

	// UpsertToolOverflow must upsert on (user_id, ref_id) and run per-user LRU eviction inside the same transaction with error propagation.
	ovfUpsert := extractFunc(srcV24, "func (s *PostgresStore) UpsertToolOverflow(")
	if !strings.Contains(ovfUpsert, "s.InTx(") ||
		!strings.Contains(ovfUpsert, "ON CONFLICT (user_id, ref_id) DO UPDATE") ||
		!strings.Contains(ovfUpsert, "ROW_NUMBER() OVER (ORDER BY last_accessed_at DESC") ||
		!strings.Contains(ovfUpsert, "SUM(byte_size) OVER (ORDER BY last_accessed_at DESC") ||
		strings.Contains(ovfUpsert, "_, _ =") {
		t.Fatalf("UpsertToolOverflow missing transactional upsert/LRU SQL invariants:\n%s", ovfUpsert)
	}

	// GetToolOverflow must scope by user_id, enforce expires_at > now, and bump last_accessed_at.
	ovfGet := extractFunc(srcV24, "func (s *PostgresStore) GetToolOverflow(")
	if !strings.Contains(ovfGet, "SET last_accessed_at = $3") ||
		!strings.Contains(ovfGet, "user_id = $1::uuid") ||
		!strings.Contains(ovfGet, "expires_at > $3") {
		t.Fatalf("GetToolOverflow missing isolation/TTL/LRU SQL invariants:\n%s", ovfGet)
	}

	// DeleteExpiredToolOverflows must delete bounded expired rows and return count & freed bytes.
	ovfGC := extractFunc(srcV24, "func (s *PostgresStore) DeleteExpiredToolOverflows(")
	if !strings.Contains(ovfGC, "expires_at <= $1") ||
		!strings.Contains(ovfGC, "ORDER BY expires_at ASC") ||
		!strings.Contains(ovfGC, "COALESCE(SUM(byte_size), 0)") {
		t.Fatalf("DeleteExpiredToolOverflows missing bounded GC SQL invariants:\n%s", ovfGC)
	}

	// PostgresStore tool_approvals transition must persist decided_via, decided_by_message_id, cancel_reason under CAS.
	rawV22, err := os.ReadFile("postgres_v22.go")
	if err != nil {
		t.Fatalf("read postgres_v22.go: %v", err)
	}
	casBody := extractFunc(string(rawV22), "func (s *PostgresStore) transitionPendingApproval(")
	for _, needle := range []string{
		"decided_via = $6",
		"decided_by_message_id = $7::uuid",
		"cancel_reason = $8",
		"status = 'pending'",
		"expires_at > $5",
	} {
		if !strings.Contains(casBody, needle) {
			t.Fatalf("transitionPendingApprovalWithAudit missing %q:\n%s", needle, casBody)
		}
	}
}

func TestMemoryStore_V24AToolOverflowQuotaLRUAndGC(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	baseNow := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// 1. Single blob > 2 MiB is UTF-8 rune-safely capped at ToolOverflowMaxSingleBytes.
	bigCJK := strings.Repeat("汉", ToolOverflowMaxSingleBytes) // 3 * 2MiB bytes
	savedBig, err := st.UpsertToolOverflow(ctx, ToolOverflowBlob{
		UserID:         "u-cap",
		Content:        bigCJK,
		ToolName:       "web_fetch",
		CreatedAt:      baseNow,
		LastAccessedAt: baseNow,
		ExpiresAt:      baseNow.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("UpsertToolOverflow big: %v", err)
	}
	if savedBig.ByteSize > ToolOverflowMaxSingleBytes {
		t.Fatalf("expected ByteSize <= %d, got %d", ToolOverflowMaxSingleBytes, savedBig.ByteSize)
	}
	if !utf8.ValidString(savedBig.Content) {
		t.Fatalf("truncated overflow content must remain valid UTF-8")
	}

	// Cross-user isolation: another user cannot read u-cap's blob.
	if _, err := st.GetToolOverflow(ctx, "u-other", savedBig.RefID, baseNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user overflow access, got %v", err)
	}

	// 2. Per-user 100-item LRU cap evicts oldest last_accessed_at first (touching item 0 protects it).
	var firstRef string
	for i := 0; i < ToolOverflowMaxUserCount+5; i++ {
		ts := baseNow.Add(time.Duration(i) * time.Second)
		b, err := st.UpsertToolOverflow(ctx, ToolOverflowBlob{
			UserID:         "u-lru",
			RefID:          fmt.Sprintf("ovf_item_%03d", i),
			Content:        fmt.Sprintf("payload-%03d", i),
			ToolName:       "web_fetch",
			CreatedAt:      ts,
			LastAccessedAt: ts,
			ExpiresAt:      baseNow.Add(24 * time.Hour),
		})
		if err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
		if i == 0 {
			firstRef = b.RefID
		}
		// Touch item 0 right before exceeding 100 so item 1 gets evicted instead of item 0!
		if i == ToolOverflowMaxUserCount-1 {
			if _, err := st.GetToolOverflow(ctx, "u-lru", firstRef, baseNow.Add(10*time.Minute)); err != nil {
				t.Fatalf("touch firstRef: %v", err)
			}
		}
	}
	if _, err := st.GetToolOverflow(ctx, "u-lru", firstRef, baseNow.Add(11*time.Minute)); err != nil {
		t.Fatalf("touched item 0 should survive LRU eviction: %v", err)
	}
	if _, err := st.GetToolOverflow(ctx, "u-lru", "ovf_item_001", baseNow.Add(11*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("oldest untouched item 1 should be evicted, got err=%v", err)
	}

	// 3. Per-user 20 MiB byte quota evicts oldest blobs cleanly.
	chunk15MB := strings.Repeat("a", 1536*1024) // 1.5 MiB each -> 14 blobs = 21 MiB > 20 MiB
	for i := 0; i < 15; i++ {
		ts := baseNow.Add(time.Duration(i) * time.Minute)
		_, err := st.UpsertToolOverflow(ctx, ToolOverflowBlob{
			UserID:         "u-bytes",
			RefID:          fmt.Sprintf("ovf_big_%02d", i),
			Content:        chunk15MB,
			ToolName:       "web_fetch",
			CreatedAt:      ts,
			LastAccessedAt: ts,
			ExpiresAt:      baseNow.Add(24 * time.Hour),
		})
		if err != nil {
			t.Fatalf("upsert big %d: %v", i, err)
		}
	}
	if _, err := st.GetToolOverflow(ctx, "u-bytes", "ovf_big_00", baseNow.Add(30*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected oldest 1.5MiB blob evicted under 20MiB user quota, got err=%v", err)
	}
	if _, err := st.GetToolOverflow(ctx, "u-bytes", "ovf_big_14", baseNow.Add(30*time.Minute)); err != nil {
		t.Fatalf("expected newest 1.5MiB blob retained, got %v", err)
	}

	// 4. Stats and expiry GC.
	statsBefore, err := st.GetToolOverflowStats(ctx)
	if err != nil || statsBefore.BlobCount == 0 || statsBefore.TotalBytes == 0 {
		t.Fatalf("expected non-empty overflow stats, got %+v err=%v", statsBefore, err)
	}
	deleted, freed, err := st.DeleteExpiredToolOverflows(ctx, baseNow.Add(25*time.Hour), 500)
	if err != nil || deleted != statsBefore.BlobCount || freed != statsBefore.TotalBytes {
		t.Fatalf("expected GC to remove all expired blobs: deleted=%d freed=%d want=%+v err=%v", deleted, freed, statsBefore, err)
	}
	statsAfter, _ := st.GetToolOverflowStats(ctx)
	if statsAfter.BlobCount != 0 || statsAfter.TotalBytes != 0 {
		t.Fatalf("expected 0 overflow stats after GC, got %+v", statsAfter)
	}
}

func TestMemoryStore_V24ATopicToolStateTracesAndApprovalAudit(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Now().UTC()

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: "b1", UserID: "u1", StartSeq: 1, EndSeq: 2, Status: TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	w1 := int64(10)
	seg, err = st.UpdateTopicSegmentToolState(ctx, "u1", seg.ID, []string{"schedule_create", "web_fetch"}, &w1)
	if err != nil {
		t.Fatalf("UpdateTopicSegmentToolState 1: %v", err)
	}
	// Monotonic: re-adding existing tools preserves initial order, and smaller watermark never regresses.
	wSmall := int64(4)
	seg, err = st.UpdateTopicSegmentToolState(ctx, "u1", seg.ID, []string{"web_fetch", "gmail_send_message"}, &wSmall)
	if err != nil {
		t.Fatalf("UpdateTopicSegmentToolState 2: %v", err)
	}
	wantTools := []string{"schedule_create", "web_fetch", "gmail_send_message"}
	if strings.Join(seg.LoadedTools, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("expected monotonic loaded_tools %v, got %v", wantTools, seg.LoadedTools)
	}
	if seg.ToolOutputsClearedThrough != 10 {
		t.Fatalf("expected watermark to stay 10, got %d", seg.ToolOutputsClearedThrough)
	}

	// Message tool traces & citations append/dedup.
	msg, err := st.CreateMessage(ctx, Message{
		BotID: "b1", UserID: "u1", Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming,
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	msg, err = st.AppendMessageToolTraces(ctx, "u1", "b1", msg.ID,
		[]protocol.ToolTraceDTO{{CallID: "c1", ActionLabel: "搜索网页", CapsuleMode: "read_group", Succeeded: true}},
		[]protocol.CitationDTO{{Index: 1, Title: "Go", Domain: "go.dev", URL: "https://go.dev"}},
	)
	if err != nil {
		t.Fatalf("AppendMessageToolTraces 1: %v", err)
	}
	msg, err = st.AppendMessageToolTraces(ctx, "u1", "b1", msg.ID,
		[]protocol.ToolTraceDTO{{CallID: "c2", ActionLabel: "阅读网页", CapsuleMode: "read_group", Succeeded: true}},
		[]protocol.CitationDTO{
			{Index: 1, Title: "Go Dup", Domain: "go.dev", URL: "https://go.dev"},
			{Index: 2, Title: "Pkg", Domain: "pkg.go.dev", URL: "https://pkg.go.dev"},
		},
	)
	if err != nil {
		t.Fatalf("AppendMessageToolTraces 2: %v", err)
	}
	if len(msg.ToolTraces) != 2 || len(msg.Citations) != 2 {
		t.Fatalf("expected 2 traces and 2 deduplicated citations, got traces=%d citations=%d", len(msg.ToolTraces), len(msg.Citations))
	}

	// Approval audit + AllowRememberForTurn invariant (true for write, false for destructive).
	apWrite, _ := st.CreateToolApproval(ctx, ToolApproval{
		UserID: "u1", BotID: "b1", MessageID: msg.ID, ToolName: "gmail_send_message",
		RiskLevel: protocol.ToolApprovalRiskWrite, ExpiresAt: now.Add(15 * time.Minute),
	})
	if !apWrite.ToDTO().AllowRememberForTurn {
		t.Fatal("expected AllowRememberForTurn=true for L2 write approval")
	}
	apDestr, _ := st.CreateToolApproval(ctx, ToolApproval{
		UserID: "u1", BotID: "b1", MessageID: msg.ID, ToolName: "google_calendar_delete_event",
		RiskLevel: protocol.ToolApprovalRiskDestructive, ExpiresAt: now.Add(15 * time.Minute),
	})
	if apDestr.ToDTO().AllowRememberForTurn {
		t.Fatal("expected AllowRememberForTurn=false for L3 destructive approval")
	}

	userMsgID := "msg-verbal-1"
	canceled, ok, err := st.CancelToolApprovalWithAudit(ctx, "u1", apWrite.ID, ToolApprovalDecisionAudit{
		DecidedVia:         "verbal",
		DecidedByMessageID: &userMsgID,
		CancelReason:       "superseded_by_verbal_edit",
	}, now)
	if err != nil || !ok {
		t.Fatalf("CancelToolApprovalWithAudit: ok=%v err=%v", ok, err)
	}
	if canceled.DecidedVia != "verbal" || canceled.DecidedByMessageID == nil || *canceled.DecidedByMessageID != userMsgID || canceled.CancelReason != "superseded_by_verbal_edit" {
		t.Fatalf("unexpected verbal cancel audit fields: %+v", canceled)
	}
}
