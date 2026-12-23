package memory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestSecretRedactor_AllPatterns(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		expect string
	}{
		{"openai_key", "my key is sk-proj-abc1234567890XYZ98765", RedactedPlaceholder},
		{"github_pat", "ghp_1234567890abcdefghij1234567890", RedactedPlaceholder},
		{"aws_key", "AKIAIOSFODNN7EXAMPLE", RedactedPlaceholder},
		{"google_key", "AIzaSyDaGmWKa4JsXZ-HjGw7ISLn_3namBGqeQe", RedactedPlaceholder},
		{"slack_bot", "xoxb-123456789012-abcdef123456", RedactedPlaceholder},
		{"jwt", "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", RedactedPlaceholder},
		{"bearer", "Authorization: Bearer super_secret_token_999", "Bearer " + RedactedPlaceholder},
		{"kv_password", "db password=MySuperSecret!99", "password=" + RedactedPlaceholder},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nabc123\n-----END RSA PRIVATE KEY-----", RedactedPlaceholder},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := RedactSecrets(tc.input)
			if !res.HadSecret {
				t.Fatalf("expected secret detection for %q", tc.input)
			}
			if !strings.Contains(res.Content, tc.expect) {
				t.Fatalf("got %q, expected to contain %q", res.Content, tc.expect)
			}
		})
	}

	benign := RedactSecrets("I prefer Go and live in Hangzhou since 2024.")
	if benign.HadSecret {
		t.Fatalf("false positive secret detection: %+v", benign)
	}
}

func TestGroundingVerifier_RejectsHallucinationAndAssistantQuotes(t *testing.T) {
	batch := []store.Message{
		{ID: "m1", Role: protocol.MessageRoleUser, Content: "I live in Hangzhou and my budget is 5000 RMB until 2026-12-31."},
		{ID: "m2", Role: protocol.MessageRoleAssistant, Content: "Noted, your phone is 13800138000."},
	}

	// Valid grounded candidate passes.
	okRes := VerifyGrounding(ExtractionCandidate{
		Scope:           protocol.MemoryScopeGlobal,
		Content:         "User lives in Hangzhou with budget 5000 RMB until 2026-12-31",
		SourceMessageID: "m1",
		SourceQuote:     "I live in Hangzhou and my budget is 5000 RMB until 2026-12-31.",
	}, batch)
	if !okRes.Passed {
		t.Fatalf("expected grounded candidate to pass, got %+v", okRes)
	}

	// Hallucinated number (9999 not in user message) must be rejected.
	badNum := VerifyGrounding(ExtractionCandidate{
		Scope:           protocol.MemoryScopeGlobal,
		Content:         "User budget is 9999 RMB",
		SourceMessageID: "m1",
		SourceQuote:     "my budget is 5000 RMB",
	}, batch)
	if badNum.Passed {
		t.Fatalf("expected hallucinated number to fail grounding")
	}

	// Quoting assistant message must be rejected.
	asstSrc := VerifyGrounding(ExtractionCandidate{
		Scope:           protocol.MemoryScopeGlobal,
		Content:         "User phone is 13800138000",
		SourceMessageID: "m2",
		SourceQuote:     "your phone is 13800138000",
	}, batch)
	if asstSrc.Passed {
		t.Fatalf("expected assistant-sourced quote to fail grounding")
	}

	// Fabricated quote (<0.85 match) must be rejected.
	badQuote := VerifyGrounding(ExtractionCandidate{
		Scope:           protocol.MemoryScopeGlobal,
		Content:         "User likes coffee",
		SourceMessageID: "m1",
		SourceQuote:     "I drink espresso every single morning in Tokyo",
	}, batch)
	if badQuote.Passed {
		t.Fatalf("expected low-similarity quote to fail grounding")
	}
}

func TestBlocklistGate_Strict088ThresholdAndAtomicRevert(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	fakeEmb := llm.NewFakeEmbedder(4)
	// Base vector [1, 0, 0, 0]
	fakeEmb.SetOverride("peanut allergy", []float32{1, 0, 0, 0})
	// Cosine = 0.90 >= 0.88 -> MUST block
	fakeEmb.SetOverride("severe nut sensitivity", []float32{0.90, 0.43589, 0, 0})
	// Cosine = 0.85 < 0.88 -> MUST NOT block (prevents false positives!)
	fakeEmb.SetOverride("likes almond latte", []float32{0.85, 0.52678, 0, 0})

	router := llm.NewRouter(st, nil, nil)
	router.SetEmbedder(fakeEmb)
	svc := NewService(st, bus, router)

	// Store an initial memory about peanut allergy.
	up, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:  "u1",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "User has a peanut allergy",
		Source:  protocol.MemorySourceManual,
		Actor:   protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("UpsertMemory: %v", err)
	}

	// Forget peanut allergy -> deletes memory + adds active blocklist rule.
	fg, err := svc.ForgetMemories(ctx, ForgetInput{
		UserID: "u1",
		Scope:  protocol.MemoryScopeGlobal,
		Query:  "peanut allergy",
		Actor:  protocol.MemoryActorAssistantTool,
	})
	if err != nil {
		t.Fatalf("ForgetMemories: %v", err)
	}
	if len(fg.RemovedMemories) != 1 || fg.RemovedMemories[0].ID != up.Memory.ID {
		t.Fatalf("expected 1 removed memory, got %+v", fg.RemovedMemories)
	}

	// Auto extraction with cosine 0.90 >= 0.88 -> BLOCKED!
	blockedOut, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:  "u1",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "severe nut sensitivity",
		Source:  protocol.MemorySourceAuto,
		Actor:   protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("auto upsert blocked test err: %v", err)
	}
	if !blockedOut.BlockedByGate {
		t.Fatal("expected cosine 0.90 candidate to be blocked by >= 0.88 gate")
	}

	// Auto extraction with cosine 0.85 < 0.88 -> ALLOWED!
	allowedOut, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:  "u1",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "likes almond latte",
		Source:  protocol.MemorySourceAuto,
		Actor:   protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("auto upsert allowed test err: %v", err)
	}
	if allowedOut.BlockedByGate || allowedOut.Memory.ID == "" {
		t.Fatalf("expected cosine 0.85 candidate to pass blocklist gate, got %+v", allowedOut)
	}

	// Atomic revert of forget revision -> restores deleted memory AND deactivates blocklist item!
	revResp, err := svc.RevertRevision(ctx, "u1", fg.Revision.ID)
	if err != nil {
		t.Fatalf("RevertRevision: %v", err)
	}
	if len(revResp.RestoredMemoryIDs) != 1 || revResp.RestoredMemoryIDs[0] != up.Memory.ID {
		t.Fatalf("expected original memory restored, got %+v", revResp.RestoredMemoryIDs)
	}
	if len(revResp.DeactivatedBlocklist) != 1 || revResp.DeactivatedBlocklist[0] != fg.BlocklistItem.ID {
		t.Fatalf("expected blocklist item deactivated, got %+v", revResp.DeactivatedBlocklist)
	}
	blList, _ := svc.ListBlocklist(ctx, "u1", protocol.MemoryScopeGlobal, nil)
	if len(blList.Items) != 0 {
		t.Fatalf("expected 0 active blocklist items after atomic revert, got %d", len(blList.Items))
	}
}

func TestHotBudget_AutoArchivePriority_SoftBufferPause_AndHardReject(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	// Configure small deterministic budget: max 100 tokens, max 5 count, +20% soft buffer => 120 tokens / 6 count.
	rawCfg, _ := json.Marshal(protocol.MemoryBudgetConfig{
		HotMaxTokens:    100,
		HotMaxCount:     5,
		SoftBufferRatio: 0.2,
	})
	_, _ = st.SetSetting(ctx, "memory_budget", rawCfg)

	svc := NewService(st, realtime.NewMemoryBus(), nil)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	// Seed 2 unprotected auto items and 5 manual/pinned items to test archive priority & soft buffer.
	auto1, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "auto fact one", Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("auto1: %v", err)
	}

	// Add 5 manual items (fills 5/5 hard count -> auto1 MUST be archived to cold, NOT deleted!).
	for i := 0; i < 5; i++ {
		if _, err := svc.UpsertMemory(ctx, UpsertInput{
			UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "manual fact " + string(rune('A'+i)), Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser, IsPinned: true,
		}); err != nil {
			t.Fatalf("manual %d: %v", i, err)
		}
	}

	// Verify auto1 was moved to cold (zero data loss!).
	reloadedAuto1, err := st.GetMemoryByID(ctx, "u1", auto1.Memory.ID)
	if err != nil || reloadedAuto1.Tier != protocol.MemoryTierCold || reloadedAuto1.Status != protocol.MemoryStatusActive {
		t.Fatalf("expected auto1 archived to cold active, got %+v (err=%v)", reloadedAuto1, err)
	}

	// Now hot is 5/5 (100% full of protected pinned manual items).
	// Per PM #3, background auto extraction MUST pause completely (skip without demoting to cold)!
	autoPaused, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "auto during red state", Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("auto during red state: %v", err)
	}
	if !autoPaused.SkippedByBudget || !autoPaused.BlockedByGate || autoPaused.Memory.ID != "" {
		t.Fatalf("expected auto memory in red state to be skipped without writing to cold, got %+v", autoPaused)
	}

	// Manual write #6 IS allowed into +20% soft buffer (6/6)!
	soft6, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "manual soft buffer item", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || soft6.Memory.Tier != protocol.MemoryTierHot {
		t.Fatalf("expected manual #6 in soft buffer hot, got %+v err=%v", soft6.Memory, err)
	}

	// Manual write #7 exceeds +20% soft buffer -> MUST fail with ERR_MEMORY_BUDGET_EXCEEDED!
	_, err = svc.UpsertMemory(ctx, UpsertInput{
		UserID: "u1", Scope: protocol.MemoryScopeGlobal, Content: "manual overflow item", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.Code != protocol.ErrMemoryBudgetExceeded {
		t.Fatalf("expected ERR_MEMORY_BUDGET_EXCEEDED, got %v", err)
	}
}

func TestOptimisticLockConflictAndZeroLatencyTTL(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, realtime.NewMemoryBus(), nil)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	exp := now.Add(1 * time.Hour)
	up, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:    "u1",
		Scope:     protocol.MemoryScopeGlobal,
		Content:   "In Hangzhou for business trip",
		Source:    protocol.MemorySourceManual,
		Actor:     protocol.MemoryActorUser,
		ExpiresAt: &exp,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Valid update bumps version 1 -> 2.
	newText := "In Hangzhou for conference"
	updated, err := svc.UpdateMemory(ctx, "u1", up.Memory.ID, protocol.UpdateMemoryRequest{
		Content: &newText,
		Version: 1,
	})
	if err != nil || updated.Version != 2 {
		t.Fatalf("update v1->v2 failed: %+v err=%v", updated, err)
	}

	// Stale edit using version 1 MUST return 409 ERR_CONFLICT with latest snapshot.
	staleText := "Stale overwrite"
	_, err = svc.UpdateMemory(ctx, "u1", up.Memory.ID, protocol.UpdateMemoryRequest{
		Content: &staleText,
		Version: 1,
	})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != 409 || appErr.Code != protocol.ErrConflict {
		t.Fatalf("expected 409 ERR_CONFLICT, got %v", err)
	}

	// Zero-latency TTL expiry: advance clock past expires_at -> immediately excluded from hot prompt read!
	now = now.Add(2 * time.Hour)
	hot, err := svc.GetHotMemoriesForPrompt(ctx, "u1", protocol.MemoryScopeGlobal, nil)
	if err != nil {
		t.Fatalf("GetHotMemoriesForPrompt: %v", err)
	}
	if len(hot) != 0 {
		t.Fatalf("expected expired memory to be excluded with zero latency, got %+v", hot)
	}
}

func TestUpsertMemory_TargetMemoryIDRejectsCrossScopeOverwrite(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, realtime.NewMemoryBus(), nil)

	globalRes, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:  "u1",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "User lives in Hangzhou",
		Source:  protocol.MemorySourceManual,
		Actor:   protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("create global memory: %v", err)
	}

	botA := "bot-a"
	botB := "bot-b"
	targetGlobalID := globalRes.Memory.ID

	// Attempt to overwrite global memory from bot-a scope using TargetMemoryID -> MUST NOT overwrite global memory!
	botARes, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:         "u1",
		Scope:          protocol.MemoryScopeBot,
		BotID:          &botA,
		TargetMemoryID: &targetGlobalID,
		Content:        "Bot A uses Rust",
		Source:         protocol.MemorySourceAuto,
		Actor:          protocol.MemoryActorAssistantTool,
	})
	if err != nil {
		t.Fatalf("upsert bot-a memory with cross-scope target: %v", err)
	}
	if botARes.Memory.ID == globalRes.Memory.ID {
		t.Fatalf("cross-scope TargetMemoryID overwrote global memory %s", globalRes.Memory.ID)
	}
	if botARes.Memory.Scope() != protocol.MemoryScopeBot || botARes.Memory.BotID == nil || *botARes.Memory.BotID != botA {
		t.Fatalf("expected new bot-a memory, got %+v", botARes.Memory)
	}

	reloadedGlobal, err := st.GetMemoryByID(ctx, "u1", globalRes.Memory.ID)
	if err != nil {
		t.Fatalf("GetMemoryByID global: %v", err)
	}
	if reloadedGlobal.Content != "User lives in Hangzhou" || reloadedGlobal.Version != 1 {
		t.Fatalf("global memory was unexpectedly modified: %+v", reloadedGlobal)
	}

	// Also verify bot-b cannot overwrite bot-a's memory via TargetMemoryID.
	targetBotAID := botARes.Memory.ID
	botBRes, err := svc.UpsertMemory(ctx, UpsertInput{
		UserID:         "u1",
		Scope:          protocol.MemoryScopeBot,
		BotID:          &botB,
		TargetMemoryID: &targetBotAID,
		Content:        "Bot B uses Python",
		Source:         protocol.MemorySourceAuto,
		Actor:          protocol.MemoryActorAssistantTool,
	})
	if err != nil {
		t.Fatalf("upsert bot-b memory with cross-bot target: %v", err)
	}
	if botBRes.Memory.ID == botARes.Memory.ID {
		t.Fatalf("cross-bot TargetMemoryID overwrote bot-a memory %s", botARes.Memory.ID)
	}
	reloadedBotA, err := st.GetMemoryByID(ctx, "u1", botARes.Memory.ID)
	if err != nil || reloadedBotA.Content != "Bot A uses Rust" || reloadedBotA.Version != 1 {
		t.Fatalf("bot-a memory was unexpectedly modified: %+v (err=%v)", reloadedBotA, err)
	}
}
