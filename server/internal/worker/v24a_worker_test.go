package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestExtractIdentifiersAndEnsureInSummary(t *testing.T) {
	sample := `
We inspected https://docs.example.com/api/v2/spec?mode=1 and edited /srv/app/internal/worker/worker.go
alongside server/internal/agent/agent.go for ticket PR-421 and issue #987.
Overflow ref ovf_a1b2c3d4e5f6 and UUID 550e8400-e29b-41d4-a716-446655440000 at commit 9f8e7d6c5b4a (release v2.4.0).
Contact dev@example.com for access.
`
	ids := ExtractIdentifiers(sample)
	wantPresent := []string{
		"https://docs.example.com/api/v2/spec?mode=1",
		"/srv/app/internal/worker/worker.go",
		"server/internal/agent/agent.go",
		"PR-421",
		"#987",
		"ovf_a1b2c3d4e5f6",
		"550e8400-e29b-41d4-a716-446655440000",
		"v2.4.0",
		"9f8e7d6c5b4a",
		"dev@example.com",
	}
	joined := strings.Join(ids, "\n")
	for _, want := range wantPresent {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected identifier %q to be extracted; got %v", want, ids)
		}
	}

	ensured := EnsureIdentifiersInSummary("Discussed API migration for PR-421.", ids)
	if !strings.Contains(ensured, "<identifiers>") || !strings.Contains(ensured, "ovf_a1b2c3d4e5f6") {
		t.Fatalf("expected missing identifiers preserved in summary tail, got: %s", ensured)
	}
	if strings.Count(ensured, "PR-421") != 1 {
		t.Fatalf("expected already-present identifier not duplicated in tail, got: %s", ensured)
	}
}

func TestWorkerTopicCompactDisablesThinkingAndPreservesIdentifiers(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	u, err := st.CreateUser(ctx, store.User{
		Email:        "worker@test.local",
		PasswordHash: "hash",
		Nickname:     "Worker",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	bot, _, err := st.EnsureDefaultBot(ctx, u.ID, nil)
	if err != nil {
		t.Fatalf("EnsureDefaultBot: %v", err)
	}
	compactMod, err := st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-test",
		DisplayName:     "Claude Test",
		IsDefault:       true,
		IsEnabled:       true,
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	rawCompactID, _ := json.Marshal(compactMod.ID)
	_, _ = st.SetSetting(ctx, store.SettingKeyCompactModelID, rawCompactID)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:   u.ID,
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		UserID:  u.ID,
		BotID:   bot.ID,
		Role:    protocol.MessageRoleUser,
		Content: "Please inspect https://example.org/spec and file /app/config/prod.yaml with ref ovf_1234567890ab",
		Status:  protocol.MessageStatusCompleted,
	})
	_, _ = st.CreateMessage(ctx, store.Message{
		UserID:  u.ID,
		BotID:   bot.ID,
		Role:    protocol.MessageRoleAssistant,
		Content: "Checked it.",
		Status:  protocol.MessageStatusCompleted,
	})

	fp := llm.NewFakeProvider()
	var captured llm.StreamRequest
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		captured = req
		return llm.FakeStreamStep{
			Chunks: []string{`{"summary":"User asked to inspect the spec and config.","key_entities":["spec"]}`},
			Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 30},
		}
	}
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(8))

	w := New(st, router, nil, usageSvc, nil)
	payload, _ := json.Marshal(map[string]string{
		"user_id":    u.ID,
		"bot_id":     bot.ID,
		"segment_id": seg.ID,
	})
	_, err = st.EnqueueJob(ctx, store.BGJob{
		Kind:     store.JobKindTopicCompact,
		Payload:  payload,
		RunAfter: time.Now().UTC().Add(-time.Second),
	})
	if err != nil {
		t.Fatalf("EnqueueJob: %v", err)
	}

	processed, err := w.ProcessOne(ctx, time.Now().UTC())
	if err != nil || !processed {
		t.Fatalf("ProcessOne topic_compact processed=%v err=%v", processed, err)
	}
	if !captured.DisableThinking {
		t.Fatalf("expected worker LLM compaction call to set DisableThinking=true")
	}
	if len(captured.Messages) == 0 || !strings.Contains(captured.Messages[0].Content, "<identifiers>") {
		t.Fatalf("expected compaction prompt to include <identifiers> block")
	}

	updatedSeg, err := st.GetTopicSegmentByID(ctx, u.ID, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	for _, want := range []string{"https://example.org/spec", "/app/config/prod.yaml", "ovf_1234567890ab"} {
		if !strings.Contains(updatedSeg.Summary, want) {
			t.Fatalf("expected compacted summary to preserve %q, got: %s", want, updatedSeg.Summary)
		}
	}
}

func TestWorkerOverflowGCDeletesExpiredAndTracksStats(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	expiredContent := strings.Repeat("x", 1024)
	activeContent := strings.Repeat("y", 512)
	_, err := st.UpsertToolOverflow(ctx, store.ToolOverflowBlob{
		RefID:          store.ComputeOverflowRefID(expiredContent),
		UserID:         "user-1",
		ToolName:       "web_fetch",
		Content:        expiredContent,
		CharCount:      len(expiredContent),
		ByteSize:       len(expiredContent),
		CreatedAt:      now.Add(-25 * time.Hour),
		LastAccessedAt: now.Add(-25 * time.Hour),
		ExpiresAt:      now.Add(-1 * time.Hour),
	})
	if err != nil {
		t.Fatalf("UpsertToolOverflow expired: %v", err)
	}
	_, err = st.UpsertToolOverflow(ctx, store.ToolOverflowBlob{
		RefID:          store.ComputeOverflowRefID(activeContent),
		UserID:         "user-1",
		ToolName:       "web_fetch",
		Content:        activeContent,
		CharCount:      len(activeContent),
		ByteSize:       len(activeContent),
		CreatedAt:      now.Add(-1 * time.Hour),
		LastAccessedAt: now.Add(-1 * time.Hour),
		ExpiresAt:      now.Add(23 * time.Hour),
	})
	if err != nil {
		t.Fatalf("UpsertToolOverflow active: %v", err)
	}

	_, err = st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindOverflowGC,
		DedupeKey: "overflow_gc",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  now.Add(-time.Second),
	})
	if err != nil {
		t.Fatalf("EnqueueJob overflow_gc: %v", err)
	}

	w := New(st, nil, nil, nil, nil)
	processed, err := w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne overflow_gc processed=%v err=%v", processed, err)
	}

	lastAt, deleted, freed := w.OverflowGCStats()
	if lastAt == nil || deleted != 1 || freed != 1024 {
		t.Fatalf("unexpected overflow GC stats: lastAt=%v deleted=%d freed=%d", lastAt, deleted, freed)
	}
	stats, err := st.GetToolOverflowStats(ctx)
	if err != nil {
		t.Fatalf("GetToolOverflowStats: %v", err)
	}
	if stats.BlobCount != 1 || stats.TotalBytes != 512 {
		t.Fatalf("expected 1 remaining blob of 512 bytes, got count=%d bytes=%d", stats.BlobCount, stats.TotalBytes)
	}
}
