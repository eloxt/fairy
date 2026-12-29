package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/server/internal/worker"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestRound1_P0_UUIDRunID_ClientMsgIDValidation_AndCreateMemoryResp(t *testing.T) {
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{
			Chunks: []string{"UUID run ok"},
			Usage:  llm.TokenUsage{InputTokens: 20, OutputTokens: 5},
		},
	)
	env, token, bot, _ := newPhase2TestEnv(t, fp, nil)

	// P0-2: Non-UUID client_msg_id must return 400 ERR_VALIDATION
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		ClientMsgID: "not-a-valid-uuid",
		Content:     "Hello",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid client_msg_id, got %d %s", resp.StatusCode, raw)
	}
	errEnv := decodeEnvelope[any](t, raw)
	if errEnv.Error == nil || errEnv.Error.Code != protocol.ErrValidation {
		t.Fatalf("expected ERR_VALIDATION, got %+v", errEnv.Error)
	}

	// P0-1: Valid UUID client_msg_id produces standard UUID run_id (no "run_" prefix)
	clientMsgID := uuid.NewString()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		ClientMsgID: clientMsgID,
		Content:     "Hello valid UUID",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send message failed: %d %s", resp.StatusCode, raw)
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	if strings.HasPrefix(sendResp.RunID, "run_") {
		t.Fatalf("run_id must not have run_ prefix, got %q", sendResp.RunID)
	}
	if _, err := uuid.Parse(sendResp.RunID); err != nil {
		t.Fatalf("run_id must be a valid UUID, got %q: %v", sendResp.RunID, err)
	}
	_ = readAllSSE(t, env.server.URL+"/v1/runs/"+sendResp.RunID+"/stream", token, "")

	// Idempotent replay with same UUID client_msg_id returns original user message without creating a duplicate
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		ClientMsgID: clientMsgID,
		Content:     "Hello valid UUID",
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("idempotent send failed: %d %s", resp.StatusCode, raw)
	}
	replayResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	if replayResp.UserMessage.ID != sendResp.UserMessage.ID {
		t.Fatalf("expected idempotent replay to return same user msg %s, got %s", sendResp.UserMessage.ID, replayResp.UserMessage.ID)
	}

	// P0-5: Create memory returns CreateMemoryResponse with Memory, Revision, RedactedSecrets, SoftLengthWarn
	longContent := strings.Repeat("a", 450)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/memories", token, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: longContent,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create memory failed: %d %s", resp.StatusCode, raw)
	}
	createMem := decodeEnvelope[protocol.CreateMemoryResponse](t, raw).Data
	if createMem.Memory.ID == "" || createMem.Revision.ID == "" {
		t.Fatalf("expected Memory and Revision in CreateMemoryResponse, got %+v", createMem)
	}
	if !createMem.SoftLengthWarn {
		t.Fatalf("expected SoftLengthWarn=true for 450-char memory")
	}
}

func TestRound1_P1_AdminModelRouting_ExtractAndCompact(t *testing.T) {
	fp := llm.NewFakeProvider(
		// Step 1: memory_extract
		llm.FakeStreamStep{
			Chunks: []string{`[]`},
			Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 20},
		},
		// Step 2: topic_compact
		llm.FakeStreamStep{
			Chunks: []string{`{"summary":"Discussed Go microservices architecture.","key_entities":["Go","microservices"]}`},
			Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 25},
		},
	)
	env, token, bot, _ := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()

	// Create dedicated saved (inactive) extract and compact models without displacing the sole active chat model
	createModel := func(name, providerID string) protocol.AdminModelDTO {
		resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
			Provider:          protocol.ProviderOpenAICompat,
			ProviderModelID:   providerID,
			DisplayName:       name,
			ContextWindow:     128000,
			MaxOutputTokens:   4096,
			PriceInputMicros:  1000000,
			PriceOutputMicros: 2000000,
			IsEnabled:         false,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create model %s failed: %d %s", name, resp.StatusCode, raw)
		}
		return decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	}
	extractModel := createModel("Extract Fast", "gpt-4o-mini")
	compactModel := createModel("Compact Fast", "gpt-4o-compact")

	// Update system settings with extract_model_id and context_compact_model_id
	resp, raw := env.doJSON(t, http.MethodPatch, "/v1/admin/settings", token, protocol.UpdateSystemSettingsRequest{
		ExtractModelID:        &extractModel.ID,
		ContextCompactModelID: &compactModel.ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update settings failed: %d %s", resp.StatusCode, raw)
	}
	gotSettings := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if gotSettings.ExtractModelID == nil || *gotSettings.ExtractModelID != extractModel.ID {
		t.Fatalf("ExtractModelID mismatch: %+v", gotSettings.ExtractModelID)
	}
	if gotSettings.ContextCompactModelID == nil || *gotSettings.ContextCompactModelID != compactModel.ID {
		t.Fatalf("ContextCompactModelID mismatch: %+v", gotSettings.ContextCompactModelID)
	}

	// Seed messages + closed topic segment for worker jobs
	owner, err := env.store.GetUserByEmail(ctx, "owner@fairy.test")
	if err != nil {
		t.Fatalf("get owner: %v", err)
	}
	seg, err := env.store.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		BotID:    bot.ID,
		UserID:   owner.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("create topic segment: %v", err)
	}
	_, _ = env.store.CreateMessage(ctx, store.Message{
		ID:             uuid.NewString(),
		BotID:          bot.ID,
		UserID:         owner.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "I build distributed Go services daily.",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
	})
	_, _ = env.store.CreateMessage(ctx, store.Message{
		ID:             uuid.NewString(),
		BotID:          bot.ID,
		UserID:         owner.ID,
		Role:           protocol.MessageRoleAssistant,
		Content:        "Noted!",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
	})

	// Enqueue memory_extract and topic_compact jobs
	now := time.Now().UTC()
	extractPayload, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID})
	_, _ = env.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "test-extract-routing",
		Payload:   extractPayload,
		RunAfter:  now,
	})
	compactPayload, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID, "segment_id": seg.ID})
	_, _ = env.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTopicCompact,
		DedupeKey: "test-compact-routing",
		Payload:   compactPayload,
		RunAfter:  now,
	})

	for i := 0; i < 4; i++ {
		processed, err := env.app.Worker.ProcessOne(ctx, now.Add(time.Second))
		if err != nil {
			t.Fatalf("worker ProcessOne: %v", err)
		}
		if !processed {
			break
		}
	}

	// Verify usage_ledger recorded the configured model IDs
	ledgers, err := env.store.ListUsageEntries(ctx, store.UsageQueryFilter{UserID: &owner.ID})
	if err != nil {
		t.Fatalf("ListUsageEntries: %v", err)
	}
	var sawExtract, sawCompact bool
	for _, entry := range ledgers {
		if entry.CallType == protocol.CallTypeMemoryExtract && entry.ModelID != nil && *entry.ModelID == extractModel.ID {
			sawExtract = true
		}
		if entry.CallType == protocol.CallTypeContextCompact && entry.ModelID != nil && *entry.ModelID == compactModel.ID {
			sawCompact = true
		}
	}
	if !sawExtract || !sawCompact {
		t.Fatalf("expected dedicated model routing in usage_ledger: sawExtract=%v sawCompact=%v ledgers=%+v", sawExtract, sawCompact, ledgers)
	}
}

func TestRound1_P1_PatchMemoryEnforcesBudget(t *testing.T) {
	env, token, _, _ := newPhase2TestEnv(t, nil, nil)

	// Set tight hot memory budget: 100 tokens max, soft buffer 0.15 -> hard limit 115 tokens
	resp, raw := env.doJSON(t, http.MethodPatch, "/v1/admin/settings", token, protocol.UpdateSystemSettingsRequest{
		MemoryBudget: &protocol.MemoryBudgetConfig{
			HotMaxTokens:    100,
			HotMaxCount:     10,
			SoftBufferRatio: 0.15,
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update memory budget failed: %d %s", resp.StatusCode, raw)
	}

	// Create a pinned memory (~15 tokens)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/memories", token, protocol.CreateMemoryRequest{
		Scope:    protocol.MemoryScopeGlobal,
		Content:  "User likes clean Go interfaces.",
		IsPinned: true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create memory failed: %d %s", resp.StatusCode, raw)
	}
	created := decodeEnvelope[protocol.CreateMemoryResponse](t, raw).Data.Memory

	// PATCH to ~250 tokens -> must be rejected with 422 ERR_MEMORY_BUDGET_EXCEEDED
	hugeContent := strings.Repeat("expanded memory content exceeding budget ", 18)
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/memories/"+created.ID, token, protocol.UpdateMemoryRequest{
		Content: &hugeContent,
		Version: created.Version,
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 ERR_MEMORY_BUDGET_EXCEEDED, got %d %s", resp.StatusCode, raw)
	}
	errEnv := decodeEnvelope[any](t, raw)
	if errEnv.Error == nil || errEnv.Error.Code != protocol.ErrMemoryBudgetExceeded {
		t.Fatalf("expected ERR_MEMORY_BUDGET_EXCEEDED, got %+v", errEnv.Error)
	}
}

func TestRound1_P1_ForgetIdempotencyAndTopicSegmentCleanup(t *testing.T) {
	env, _, bot, _ := newPhase2TestEnv(t, nil, nil)
	ctx := context.Background()
	owner, _ := env.store.GetUserByEmail(ctx, "owner@fairy.test")
	botID := bot.ID

	// Create a bot memory and a closed topic segment mentioning "peanuts"
	_, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  owner.ID,
		Scope:   protocol.MemoryScopeBot,
		BotID:   &botID,
		Content: "User eats peanuts for snack",
		Source:  protocol.MemorySourceExplicit,
		Actor:   protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("upsert memory: %v", err)
	}
	seg, err := env.store.CreateTopicSegment(ctx, store.TopicSegment{
		ID:          uuid.NewString(),
		BotID:       botID,
		UserID:      owner.ID,
		StartSeq:    1,
		EndSeq:      4,
		Summary:     "User talked about eating peanuts every afternoon.",
		KeyEntities: []string{"peanuts", "snack"},
		Embedding:   []float32{0.1, 0.2, 0.3, 0.4},
		Status:      store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("create topic segment: %v", err)
	}

	trigID := uuid.NewString()
	// 1. First ForgetMemories deletes memory, adds blocklist, and scrubs closed topic_segment
	res1, err := env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID:           owner.ID,
		Scope:            protocol.MemoryScopeBot,
		BotID:            &botID,
		Query:            "peanuts",
		Actor:            protocol.MemoryActorAssistantTool,
		TriggerMessageID: &trigID,
	})
	if err != nil {
		t.Fatalf("ForgetMemories 1: %v", err)
	}
	if res1.Revision.ID == "" || res1.BlocklistItem.ID == "" {
		t.Fatalf("expected revision and blocklist item, got %+v", res1)
	}
	if res1.CleanedSegments < 1 {
		t.Fatalf("expected CleanedSegments >= 1, got %d", res1.CleanedSegments)
	}
	scrubbedSeg, err := env.store.GetTopicSegmentByID(ctx, owner.ID, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if scrubbedSeg.Summary != "" || len(scrubbedSeg.KeyEntities) != 0 || len(scrubbedSeg.Embedding) != 0 {
		t.Fatalf("expected closed topic segment matching forget intent to be cleared, got %+v", scrubbedSeg)
	}

	// 2. Second ForgetMemories with same (TriggerMessageID, Scope, Query) is idempotent
	revsBefore, _ := env.store.ListMemoryRevisions(ctx, owner.ID, &botID, 50)
	res2, err := env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID:           owner.ID,
		Scope:            protocol.MemoryScopeBot,
		BotID:            &botID,
		Query:            "peanuts",
		Actor:            protocol.MemoryActorAssistantTool,
		TriggerMessageID: &trigID,
	})
	if err != nil {
		t.Fatalf("ForgetMemories 2: %v", err)
	}
	revsAfter, _ := env.store.ListMemoryRevisions(ctx, owner.ID, &botID, 50)
	if len(revsAfter) != len(revsBefore) || res2.Revision.ID != res1.Revision.ID {
		t.Fatalf("expected idempotent replay without new revision: before=%d after=%d id1=%s id2=%s",
			len(revsBefore), len(revsAfter), res1.Revision.ID, res2.Revision.ID)
	}

	// 3. Revert the forget revision -> retrying the same trigger must skip forgetting!
	if _, err := env.app.MemorySvc.RevertRevision(ctx, owner.ID, res1.Revision.ID); err != nil {
		t.Fatalf("RevertRevision: %v", err)
	}
	revsBefore3, _ := env.store.ListMemoryRevisions(ctx, owner.ID, &botID, 50)
	res3, err := env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID:           owner.ID,
		Scope:            protocol.MemoryScopeBot,
		BotID:            &botID,
		Query:            "peanuts",
		Actor:            protocol.MemoryActorAssistantTool,
		TriggerMessageID: &trigID,
	})
	if err != nil {
		t.Fatalf("ForgetMemories 3 after undo: %v", err)
	}
	revsAfter3, _ := env.store.ListMemoryRevisions(ctx, owner.ID, &botID, 50)
	if len(revsAfter3) != len(revsBefore3) || !res3.SkippedByUndo || len(res3.RemovedMemories) != 0 {
		t.Fatalf("expected forget after user undo to be skipped: before=%d after=%d skipped=%v removed=%d",
			len(revsBefore3), len(revsAfter3), res3.SkippedByUndo, len(res3.RemovedMemories))
	}
}

func TestRound1_P1_WorkerActionUpdateAndPersistedCursor(t *testing.T) {
	ctx := context.Background()
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(memStore)

	fp := llm.NewFakeProvider()
	router := llm.NewRouter(memStore, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, wrapLegacySendMessageProvider(fp))
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-secret-key-for-worker-cursor",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
	}
	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{LLMRouter: router})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	owner, _ := memStore.GetUserByEmail(ctx, "owner@fairy.test")
	bots, _ := memStore.ListBots(ctx, owner.ID, "")
	bot := bots[0]
	_, _ = memStore.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude",
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})

	// Seed existing active bot memory
	botID := bot.ID
	existing, err := application.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  owner.ID,
		Scope:   protocol.MemoryScopeBot,
		BotID:   &botID,
		Content: "User uses Vim as primary editor",
		Source:  protocol.MemorySourceAuto,
		Actor:   protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	// Seed user+assistant messages
	userMsg, _ := memStore.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   bot.ID,
		UserID:  owner.ID,
		Role:    protocol.MessageRoleUser,
		Content: "I switched from Vim to Neovim this week.",
		Status:  protocol.MessageStatusCompleted,
	})
	_, _ = memStore.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   bot.ID,
		UserID:  owner.ID,
		Role:    protocol.MessageRoleAssistant,
		Content: "Nice upgrade!",
		Status:  protocol.MessageStatusCompleted,
	})

	// Configure fake LLM with action:"update" + target_memory_id + grounded source_message_id & source_quote
	updateJSON, _ := json.Marshal([]map[string]any{{
		"action":            "update",
		"target_memory_id":  existing.Memory.ID,
		"scope":             "bot",
		"content":           "User switched from Vim to Neovim",
		"source_message_id": userMsg.ID,
		"source_quote":      "I switched from Vim to Neovim",
	}})
	fp.Steps = append(fp.Steps, llm.FakeStreamStep{
		Chunks: []string{string(updateJSON)},
		Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 20},
	})

	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID})
	_, _ = memStore.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "cursor-test-1",
		Payload:   payload,
		RunAfter:  now,
	})
	if _, err := application.Worker.ProcessOne(ctx, now.Add(time.Second)); err != nil {
		t.Fatalf("ProcessOne 1: %v", err)
	}

	// Verify V2.8 D3 bi-temporal supersede of target_memory_id and LastExtractedSeq persisted on bot
	updatedMem, err := memStore.GetMemoryByID(ctx, owner.ID, existing.Memory.ID)
	if err != nil {
		t.Fatalf("GetMemoryByID: %v", err)
	}
	if updatedMem.Status != protocol.MemoryStatusSuperseded || updatedMem.ValidUntil == nil || updatedMem.SupersededBy == nil || *updatedMem.SupersededBy == "" {
		t.Fatalf("expected V2.8 D3 bi-temporal supersede on target_memory_id, got %+v", updatedMem)
	}
	newMem, err := memStore.GetMemoryByID(ctx, owner.ID, *updatedMem.SupersededBy)
	if err != nil {
		t.Fatalf("GetMemoryByID superseded_by: %v", err)
	}
	if newMem.Status != protocol.MemoryStatusActive || newMem.ValidUntil != nil || newMem.Content != "User switched from Vim to Neovim" || newMem.FactGroupID != updatedMem.FactGroupID {
		t.Fatalf("expected new active superseded version sharing fact_group_id, got %+v (old=%+v)", newMem, updatedMem)
	}
	updatedBot, _ := memStore.GetBotByID(ctx, owner.ID, bot.ID)
	if updatedBot.LastExtractedSeq < 2 {
		t.Fatalf("expected persisted LastExtractedSeq >= 2, got %d", updatedBot.LastExtractedSeq)
	}

	// Simulate worker restart with a brand-new Worker instance; enqueue job with NO new messages -> must NOT call LLM!
	callsBeforeRestart := len(fp.CapturedRequests())
	freshWorker := worker.New(memStore, router, application.MemorySvc, usageSvc, nil)
	_, _ = memStore.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "cursor-test-2",
		Payload:   payload,
		RunAfter:  now,
	})
	if _, err := freshWorker.ProcessOne(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatalf("ProcessOne 2 after restart: %v", err)
	}
	if len(fp.CapturedRequests()) != callsBeforeRestart {
		t.Fatalf("expected fresh worker to respect persisted LastExtractedSeq and skip LLM, calls before=%d after=%d",
			callsBeforeRestart, len(fp.CapturedRequests()))
	}
}

func TestRound1_P1_CrossInstanceStreamAndStop(t *testing.T) {
	ctx := context.Background()
	sharedStore := store.NewMemoryStore()
	sharedBus := realtime.NewMemoryBus()
	sharedCache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = sharedBus.Close()
		_ = sharedCache.Close()
	})

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "shared-cluster-jwt-secret-key-32b!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		LoginRateLimitMax:      100,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		AllowOrigin:            "*",
	}

	// Slow stream on Instance A
	fpA := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks:     []string{"chunk1 ", "chunk2 ", "chunk3 ", "chunk4 ", "chunk5 ", "chunk6 "},
		ChunkDelay: 120 * time.Millisecond,
		Usage:      llm.TokenUsage{InputTokens: 30, OutputTokens: 12},
	})
	usageA := usage.NewService(sharedStore)
	routerA := llm.NewRouter(sharedStore, usageA, nil)
	routerA.RegisterProvider(protocol.ProviderAnthropic, wrapLegacySendMessageProvider(fpA))
	routerA.SetEmbedder(llm.NewFakeEmbedder(16))

	appA, err := app.NewWithOptions(cfg, sharedStore, sharedBus, sharedCache, app.Options{LLMRouter: routerA})
	if err != nil {
		t.Fatalf("app.NewWithOptions A: %v", err)
	}
	if err := appA.Bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap A: %v", err)
	}

	// Instance B shares store/bus/cache but has its own empty local runs map!
	usageB := usage.NewService(sharedStore)
	routerB := llm.NewRouter(sharedStore, usageB, nil)
	routerB.RegisterProvider(protocol.ProviderAnthropic, llm.NewFakeProvider())
	routerB.SetEmbedder(llm.NewFakeEmbedder(16))
	appB, err := app.NewWithOptions(cfg, sharedStore, sharedBus, sharedCache, app.Options{LLMRouter: routerB})
	if err != nil {
		t.Fatalf("app.NewWithOptions B: %v", err)
	}

	tsA := httptest.NewServer(appA.Handler())
	tsB := httptest.NewServer(appB.Handler())
	t.Cleanup(func() {
		tsA.Close()
		tsB.Close()
	})

	envA := &testEnv{app: appA, store: sharedStore, bus: sharedBus, cache: sharedCache, server: tsA}
	envB := &testEnv{app: appB, store: sharedStore, bus: sharedBus, cache: sharedCache, server: tsB}

	// Login and create model on Instance A
	resp, raw := envA.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    cfg.BootstrapAdminEmail,
		Password: cfg.BootstrapAdminPassword,
		DeviceID: "dev-cluster",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d %s", resp.StatusCode, raw)
	}
	token := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude",
		SupportsTools:   false,
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = envA.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	bot := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots[0]

	// Start message run on Instance A
	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Stream slowly across instances",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send on A failed: %d %s", resp.StatusCode, raw)
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data

	// Stream from Instance B in background while stopping via Instance B after 180ms
	framesCh := make(chan []sseFrame, 1)
	go func() {
		framesCh <- readAllSSE(t, tsB.URL+"/v1/runs/"+sendResp.RunID+"/stream", token, "")
	}()

	time.Sleep(180 * time.Millisecond)
	stopResp, stopRaw := envB.doJSON(t, http.MethodPost, "/v1/runs/"+sendResp.RunID+"/stop", token, nil)
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("cross-instance stop on B failed: %d %s", stopResp.StatusCode, stopRaw)
	}

	frames := <-framesCh
	var sawDelta, sawStopped bool
	for _, f := range frames {
		if protocol.SSEEventType(f.Event) == protocol.SSEEventDelta {
			sawDelta = true
		}
		if protocol.SSEEventType(f.Event) == protocol.SSEEventStopped {
			sawStopped = true
		}
	}
	if !sawDelta || !sawStopped {
		t.Fatalf("expected cross-instance SSE stream on B to receive delta + stopped, got %+v", frames)
	}
}

func TestRound1_P1_StrictBlocklistPanelVsCombinedWriteGate(t *testing.T) {
	env, token, bot, _ := newPhase2TestEnv(t, nil, nil)
	ctx := context.Background()
	owner, _ := env.store.GetUserByEmail(ctx, "owner@fairy.test")
	botID := bot.ID

	// Add one global blocklist ("espresso") and one bot blocklist ("kubernetes")
	_, err := env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID: owner.ID,
		Scope:  protocol.MemoryScopeGlobal,
		Query:  "espresso",
		Actor:  protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("global forget: %v", err)
	}
	_, err = env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID: owner.ID,
		Scope:  protocol.MemoryScopeBot,
		BotID:  &botID,
		Query:  "kubernetes",
		Actor:  protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("bot forget: %v", err)
	}

	// Panel query for scope=bot MUST strictly return ONLY bot-scoped blocklist items!
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/memories/blocklist?scope=bot&bot_id="+bot.ID, token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bot blocklist failed: %d %s", resp.StatusCode, raw)
	}
	botBL := decodeEnvelope[protocol.ListMemoryBlocklistResponse](t, raw).Data.Items
	if len(botBL) != 1 || botBL[0].Scope != protocol.MemoryScopeBot || !strings.Contains(botBL[0].IntentText, "kubernetes") {
		t.Fatalf("bot blocklist panel must strictly exclude global items, got %+v", botBL)
	}

	// Panel query for scope=global MUST strictly return ONLY global items!
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/memories/blocklist?scope=global", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list global blocklist failed: %d %s", resp.StatusCode, raw)
	}
	globalBL := decodeEnvelope[protocol.ListMemoryBlocklistResponse](t, raw).Data.Items
	if len(globalBL) != 1 || globalBL[0].Scope != protocol.MemoryScopeGlobal || !strings.Contains(globalBL[0].IntentText, "espresso") {
		t.Fatalf("global blocklist panel must strictly contain global item, got %+v", globalBL)
	}

	// Write gate for auto memory on this bot MUST still enforce the global blocklist ("espresso")!
	blockedRes, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  owner.ID,
		Scope:   protocol.MemoryScopeBot,
		BotID:   &botID,
		Content: "User drinks espresso every morning",
		Source:  protocol.MemorySourceAuto,
		Actor:   protocol.MemoryActorAsyncWorker,
	})
	if err != nil || !blockedRes.BlockedByGate {
		t.Fatalf("expected combined write gate to block bot auto memory matching global blocklist, got res=%+v err=%v", blockedRes, err)
	}
}

func TestRound1_P1_RetryMessageWithoutDuplicateUser(t *testing.T) {
	fp := llm.NewFakeProvider(
		// Attempt 1 fails
		llm.FakeStreamStep{Err: errors.New("upstream 502")},
		// Attempt 2 succeeds
		llm.FakeStreamStep{
			Chunks: []string{"Recovered answer!"},
			Usage:  llm.TokenUsage{InputTokens: 20, OutputTokens: 6},
		},
	)
	env, token, bot, _ := newPhase2TestEnv(t, fp, nil)

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Please answer reliably",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("initial send failed: %d %s", resp.StatusCode, raw)
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readAllSSE(t, env.server.URL+"/v1/runs/"+sendResp.RunID+"/stream", token, "")

	// Retry via POST /v1/bots/{id}/messages/{msg_id}/retry
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages/"+sendResp.UserMessage.ID+"/retry", token, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("retry failed: %d %s", resp.StatusCode, raw)
	}
	retryResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	if retryResp.UserMessage.ID != sendResp.UserMessage.ID {
		t.Fatalf("retry must reuse original user message ID %s, got %s", sendResp.UserMessage.ID, retryResp.UserMessage.ID)
	}
	if retryResp.RunID == sendResp.RunID {
		t.Fatalf("retry must create a new run")
	}
	if _, err := uuid.Parse(retryResp.RunID); err != nil {
		t.Fatalf("retry run_id must be valid UUID, got %q", retryResp.RunID)
	}
	_ = readAllSSE(t, env.server.URL+"/v1/runs/"+retryResp.RunID+"/stream", token, "")

	// Verify only 1 user message exists in conversation
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	listResp := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data
	userCount := 0
	for _, m := range listResp.Messages {
		if m.Role == protocol.MessageRoleUser {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("expected exactly 1 user message after retry (no duplicates), got %d", userCount)
	}

	// Retrying once completed must be rejected (400 ERR_VALIDATION)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages/"+sendResp.UserMessage.ID+"/retry", token, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when retrying completed message, got %d %s", resp.StatusCode, raw)
	}
}

func TestRound1_P1_DisableUserCancelsActiveRun_AndLogoutAllDevicesBumpsTokenVersion(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks:     []string{"slow1 ", "slow2 ", "slow3 ", "slow4 ", "slow5 "},
		ChunkDelay: 120 * time.Millisecond,
	})
	env, ownerToken, _, _ := newPhase2TestEnv(t, fp, nil)

	// Register & approve User A
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "alice@fairy.test",
		Password: "Password123!",
		Nickname: "Alice",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register alice failed: %d %s", resp.StatusCode, raw)
	}
	alice := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+alice.ID+"/approve", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve alice failed: %d %s", resp.StatusCode, raw)
	}
	approved := decodeEnvelope[protocol.AdminApproveUserResponse](t, raw).Data

	// Alice logs in on device 1 & device 2
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "alice@fairy.test",
		Password: "Password123!",
		DeviceID: "alice-dev-1",
		Platform: protocol.PlatformMacOS,
	})
	aliceTok1 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "alice@fairy.test",
		Password: "Password123!",
		DeviceID: "alice-dev-2",
		Platform: protocol.PlatformMacOS,
	})
	aliceTok2 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Test Logout(all_devices=true) bumps token_version and invalidates device 2's access token immediately!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/logout", aliceTok1.AccessToken, protocol.LogoutRequest{
		AllDevices: true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout all devices failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", aliceTok2.AccessToken, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected device 2 access token to be immediately invalidated after all_devices logout, got %d %s", resp.StatusCode, raw)
	}

	// Re-login Alice and start a slow streaming run, then Owner disables Alice -> active run must cancel promptly!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "alice@fairy.test",
		Password: "Password123!",
		DeviceID: "alice-dev-3",
		Platform: protocol.PlatformMacOS,
	})
	aliceTok3 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+approved.DefaultBot.ID+"/messages", aliceTok3.AccessToken, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Long running request before disable",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("alice send failed: %d %s", resp.StatusCode, raw)
	}
	runResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data

	framesCh := make(chan []sseFrame, 1)
	go func() {
		framesCh <- readAllSSE(t, env.server.URL+"/v1/runs/"+runResp.RunID+"/stream", aliceTok3.AccessToken, "")
	}()
	time.Sleep(150 * time.Millisecond)

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+alice.ID+"/disable", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable alice failed: %d %s", resp.StatusCode, raw)
	}

	select {
	case frames := <-framesCh:
		if len(frames) == 0 {
			t.Fatalf("expected SSE stream to terminate with frames upon user disable")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("active run SSE did not cancel promptly after DisableUser")
	}

	// Alice's token must now be rejected
	resp, _ = env.doJSON(t, http.MethodGet, "/v1/bots", aliceTok3.AccessToken, nil)
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected disabled user token rejected, got %d", resp.StatusCode)
	}
}

func TestRound1_P2_ResetPasswordRateLimit_AndTrustProxy(t *testing.T) {
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-secret-for-ratelimit-32bytes!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		LoginRateLimitMax:      3,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		AllowOrigin:            "*",
		TrustProxy:             false,
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	application, err := app.New(cfg, memStore, memBus, memCache)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	_ = application.Bootstrap(context.Background())
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})

	// Send 4 requests with DIFFERENT forged X-Forwarded-For headers; because TrustProxy=false,
	// they all count against the same remote IP and the 4th must return 429!
	for i := 1; i <= 4; i++ {
		body, _ := json.Marshal(protocol.ResetPasswordRequest{
			Email:       "owner@fairy.test",
			Code:        "000000",
			NewPassword: "NewPassword123!",
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/auth/reset-password", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('0'+i)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		resp.Body.Close()
		if i <= 3 && resp.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("attempt %d should not be rate limited yet", i)
		}
		if i == 4 && resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("attempt 4 expected 429 (TrustProxy=false must ignore forged XFF), got %d", resp.StatusCode)
		}
	}
}

func TestRound1_P2_DeleteBotCleansMemoryRevisions(t *testing.T) {
	env, token, _, _ := newPhase2TestEnv(t, nil, nil)
	ctx := context.Background()
	owner, _ := env.store.GetUserByEmail(ctx, "owner@fairy.test")

	// Create custom bot
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots", token, protocol.CreateBotRequest{
		Name: "TempBot",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create bot failed: %d %s", resp.StatusCode, raw)
	}
	customBot := decodeEnvelope[protocol.BotDTO](t, raw).Data

	// Create one global memory and one bot-scoped memory
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/memories", token, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: "Global durable preference",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create global memory failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/memories", token, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeBot,
		BotID:   &customBot.ID,
		Content: "Bot-only secret note",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create bot memory failed: %d %s", resp.StatusCode, raw)
	}

	botRevsBefore, _ := env.store.ListMemoryRevisions(ctx, owner.ID, &customBot.ID, 50)
	if len(botRevsBefore) == 0 {
		t.Fatalf("expected bot memory revisions before delete")
	}

	// Delete custom bot
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+customBot.ID, token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete bot failed: %d %s", resp.StatusCode, raw)
	}

	// Bot revisions must be purged, while global revisions remain intact
	botRevsAfter, _ := env.store.ListMemoryRevisions(ctx, owner.ID, &customBot.ID, 50)
	if len(botRevsAfter) != 0 {
		t.Fatalf("expected 0 bot memory_revisions after DeleteBot, got %d", len(botRevsAfter))
	}
	globalRevsAfter, _ := env.store.ListMemoryRevisions(ctx, owner.ID, nil, 50)
	if len(globalRevsAfter) == 0 {
		t.Fatalf("expected global memory_revisions to remain intact after DeleteBot")
	}
}

func TestRound1_P2_ShutdownCancelsSSE(t *testing.T) {
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	defer shutdownCancel()

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-secret-for-shutdown-sse-32b!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		ShutdownCtx: shutdownCtx,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	_ = application.Bootstrap(context.Background())
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})
	env := &testEnv{app: application, store: memStore, bus: memBus, cache: memCache, server: ts}
	token := env.loginOwner(t).AccessToken

	connectedCh := make(chan int, 1)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/sync/events", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			connectedCh <- 0
			return
		}
		defer resp.Body.Close()
		connectedCh <- resp.StatusCode
		buf := make([]byte, 1024)
		for {
			if _, err := resp.Body.Read(buf); err != nil {
				return
			}
		}
	}()

	statusCode := <-connectedCh
	if statusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from /v1/sync/events SSE stream, got %d", statusCode)
	}
	time.Sleep(50 * time.Millisecond)
	shutdownCancel()

	select {
	case <-doneCh:
		// SSE stream exited promptly on server shutdown!
	case <-time.After(2 * time.Second):
		t.Fatalf("SSE stream did not exit promptly after ShutdownCtx cancel")
	}
}

func TestRound1_PM1_RejectedUserRestoreProvisionsDefaultBot(t *testing.T) {
	env, ownerToken, _, _ := newPhase2TestEnv(t, nil, nil)

	// Register Bob -> Owner rejects Bob
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "bob@fairy.test",
		Password: "Password123!",
		Nickname: "Bob",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register bob failed: %d %s", resp.StatusCode, raw)
	}
	bob := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bob.ID+"/reject", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject bob failed: %d %s", resp.StatusCode, raw)
	}

	// Re-registering same email returns 409 ERR_EMAIL_EXISTS
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "bob@fairy.test",
		Password: "Password123!",
		Nickname: "Bob2",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 ERR_EMAIL_EXISTS, got %d %s", resp.StatusCode, raw)
	}
	errEnv := decodeEnvelope[any](t, raw)
	if errEnv.Error == nil || errEnv.Error.Code != protocol.ErrEmailExists {
		t.Fatalf("expected ERR_EMAIL_EXISTS, got %+v", errEnv.Error)
	}

	// Owner restores rejected Bob -> active + default Fairy bot provisioned idempotently
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bob.ID+"/restore", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore rejected bob failed: %d %s", resp.StatusCode, raw)
	}

	// Bob logs in and sees default Fairy bot
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob@fairy.test",
		Password: "Password123!",
		DeviceID: "bob-dev-1",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restored bob login failed: %d %s", resp.StatusCode, raw)
	}
	bobToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", bobToken, nil)
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	if len(bots) != 1 || !bots[0].IsDefault {
		t.Fatalf("expected 1 default Fairy bot after restoring rejected user, got %+v", bots)
	}
}

func TestRound1_PM3_SoftBufferSkipsWorkerLLMCall(t *testing.T) {
	msgID := uuid.NewString()
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{fmt.Sprintf(`[{"scope":"bot","action":"create","memory_kind":"semantic","content":"User likes hiking on weekends","source_message_id":%q,"source_quote":"I also like hiking on weekends."}]`, msgID)},
	})
	env, token, bot, _ := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()
	owner, _ := env.store.GetUserByEmail(ctx, "owner@fairy.test")

	// Set tiny hot count limit = 1 so 1 memory puts both scopes into AutoExtractPaused=true
	resp, raw := env.doJSON(t, http.MethodPatch, "/v1/admin/settings", token, protocol.UpdateSystemSettingsRequest{
		MemoryBudget: &protocol.MemoryBudgetConfig{
			HotMaxTokens:    2000,
			HotMaxCount:     1,
			SoftBufferRatio: 0.5,
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update memory budget failed: %d %s", resp.StatusCode, raw)
	}

	// Fill global & bot scopes to 1 item each (hitting HotMaxCount -> AutoExtractPaused=true)
	_, _ = env.doJSON(t, http.MethodPost, "/v1/memories", token, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: "Global slot full",
	})
	_, _ = env.doJSON(t, http.MethodPost, "/v1/memories", token, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeBot,
		BotID:   &bot.ID,
		Content: "Bot slot full",
	})
	_, _ = env.store.CreateMessage(ctx, store.Message{
		ID:      msgID,
		BotID:   bot.ID,
		UserID:  owner.ID,
		Role:    protocol.MessageRoleUser,
		Content: "I also like hiking on weekends.",
		Status:  protocol.MessageStatusCompleted,
	})

	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{"user_id": owner.ID, "bot_id": bot.ID})
	_, _ = env.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "pm3-skip-llm",
		Payload:   payload,
		RunAfter:  now,
	})
	if _, err := env.app.Worker.ProcessOne(ctx, now.Add(time.Second)); err != nil {
		t.Fatalf("ProcessOne: %v", err)
	}
	// V2.8 P2-4: regular hot-budget pause no longer short-circuits the entire extraction call
	// (so decoupled procedural rules and temporary complete/cancel still run), while the
	// transactional hot-budget guard strictly blocks adding the regular semantic memory.
	bID := bot.ID
	botMems, err := env.app.MemorySvc.ListMemories(ctx, owner.ID, protocol.MemoryScopeBot, &bID, nil)
	if err != nil {
		t.Fatalf("ListMemories bot: %v", err)
	}
	if len(botMems.Memories) != 1 || botMems.Memories[0].Content != "Bot slot full" {
		t.Fatalf("expected transactional hot-budget guard to block extra regular memory when paused, got %+v", botMems.Memories)
	}
}

func TestRound1_PM5_GlobalEmbeddingConfigAndBilling(t *testing.T) {
	// Mock OpenAI-compat embedding server verifying the decrypted API key is sent in Authorization header.
	var gotAuthHeader string
	embSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.25,0.5,0.75]}],"usage":{"prompt_tokens":1000}}`))
	}))
	defer embSrv.Close()

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "pm5-embedding-secretbox-key-32b!!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	application, err := app.New(cfg, memStore, memBus, memCache)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})
	env := &testEnv{app: application, store: memStore, bus: memBus, cache: memCache, server: ts}
	token := env.loginOwner(t).AccessToken

	// 1. POST /v1/admin/models MUST reject provider="embedding"
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderEmbedding,
		ProviderModelID: "text-embedding-3-small",
		DisplayName:     "Bad Embedding In Models",
		IsEnabled:       true,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting provider=embedding on /v1/admin/models, got %d %s", resp.StatusCode, raw)
	}

	// Even if a legacy embedding row exists in DB, GET /v1/models must exclude it
	_, _ = memStore.CreateModel(context.Background(), store.Model{
		Provider:        protocol.ProviderEmbedding,
		ProviderModelID: "legacy-emb",
		DisplayName:     "Legacy Emb",
		IsEnabled:       true,
	})
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/models", token, nil)
	modelsResp := decodeEnvelope[protocol.ListModelsResponse](t, raw).Data
	for _, m := range modelsResp.Models {
		if m.Provider == protocol.ProviderEmbedding {
			t.Fatalf("GET /v1/models must never expose provider=embedding, got %+v", m)
		}
	}

	// 2. PUT /v1/admin/embedding-config encrypts API key and returns masked key
	resp, raw = env.doJSON(t, http.MethodPut, "/v1/admin/embedding-config", token, protocol.UpdateEmbeddingConfigRequest{
		Provider:         protocol.ProviderOpenAICompat,
		BaseURL:          embSrv.URL,
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "Global OpenAI Embedding",
		APIKey:           "sk-emb-super-secret-9876",
		Dimensions:       3,
		PriceInputMicros: 200000, // $0.20 / 1M tokens -> 1000 tokens = 200 micros
		Enabled:          true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT embedding-config failed: %d %s", resp.StatusCode, raw)
	}
	dto1 := decodeEnvelope[protocol.EmbeddingConfigDTO](t, raw).Data
	if !dto1.HasAPIKey || dto1.APIKeyMasked == "" || strings.Contains(dto1.APIKeyMasked, "super-secret") {
		t.Fatalf("expected masked API key, got %+v", dto1)
	}

	// Verify ciphertext stored in system_settings["embedding_config"] is encrypted (enc:v1:)
	rawSetting, ok, err := memStore.GetSetting(context.Background(), "embedding_config")
	if err != nil || !ok {
		t.Fatalf("get embedding_config setting: ok=%v err=%v", ok, err)
	}
	if strings.Contains(string(rawSetting.ValueJSON), "sk-emb-super-secret-9876") || !strings.Contains(string(rawSetting.ValueJSON), "enc:v1:") {
		t.Fatalf("embedding_config in DB must store AES-GCM ciphertext, got: %s", string(rawSetting.ValueJSON))
	}

	// 3. Subsequent PUT with empty api_key preserves existing encrypted key
	resp, raw = env.doJSON(t, http.MethodPut, "/v1/admin/embedding-config", token, protocol.UpdateEmbeddingConfigRequest{
		Provider:         protocol.ProviderOpenAICompat,
		BaseURL:          embSrv.URL,
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "Global OpenAI Embedding v2",
		APIKey:           "",
		Dimensions:       3,
		PriceInputMicros: 200000,
		Enabled:          true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT embedding-config preserve key failed: %d %s", resp.StatusCode, raw)
	}
	dto2 := decodeEnvelope[protocol.EmbeddingConfigDTO](t, raw).Data
	if !dto2.HasAPIKey || dto2.APIKeyMasked != dto1.APIKeyMasked {
		t.Fatalf("empty api_key must preserve existing key: before=%+v after=%+v", dto1, dto2)
	}

	// 4. Router.EmbedAndBill decrypts key, calls embedding server, and bills usage_ledger with model_id=nil
	owner, _ := memStore.GetUserByEmail(context.Background(), "owner@fairy.test")
	vecs, err := application.Router.EmbedAndBill(context.Background(), owner.ID, nil, nil, []string{"hello pgvector"})
	if err != nil {
		t.Fatalf("EmbedAndBill: %v", err)
	}
	if len(vecs) != 1 || len(vecs[0]) != 3 {
		t.Fatalf("unexpected vectors: %+v", vecs)
	}
	if gotAuthHeader != "Bearer sk-emb-super-secret-9876" {
		t.Fatalf("expected decrypted Bearer key on embedding HTTP call, got %q", gotAuthHeader)
	}

	ledgers, _ := memStore.ListUsageEntries(context.Background(), store.UsageQueryFilter{UserID: &owner.ID})
	var foundEmbLedger bool
	for _, entry := range ledgers {
		if entry.CallType == protocol.CallTypeMemoryEmbedding {
			foundEmbLedger = true
			if entry.ModelID != nil {
				t.Fatalf("memory_embedding usage_ledger must have nil ModelID, got %v", *entry.ModelID)
			}
			if entry.InputTokens != 1000 || entry.CostUSDMicros != 200 {
				t.Fatalf("expected InputTokens=1000 CostUSDMicros=200, got tokens=%d cost=%d", entry.InputTokens, entry.CostUSDMicros)
			}
		}
	}
	if !foundEmbLedger {
		t.Fatalf("expected memory_embedding entry in usage_ledger, got %+v", ledgers)
	}
}

func TestV42_RegenerateRouteReturns404AndRetryBroadcastsSuperseded(t *testing.T) {
	partialArgs, _ := json.Marshal(map[string]any{"content": "Partial output before upstream failure"})
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{ID: "tc-v42-b1", Name: "send_message", Arguments: partialArgs}},
			Usage:     llm.TokenUsage{InputTokens: 15, OutputTokens: 6},
		},
		llm.FakeStreamStep{
			Err: errors.New("upstream 502"),
		},
		llm.FakeStreamStep{
			Chunks: []string{"Recovered on retry!"},
			Usage:  llm.TokenUsage{InputTokens: 15, OutputTokens: 6},
		},
	)
	env, token, bot, _ := newPhase2TestEnv(t, fp, nil)

	// 1. P2-3: Removed POST /v1/bots/{id}/messages/regenerate endpoint MUST return HTTP 404
	resp404, raw404 := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages/regenerate", token, map[string]any{})
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected HTTP 404 for removed regenerate route, got %d %s", resp404.StatusCode, raw404)
	}

	// 2. P2-4: Send a message whose first assistant stream fails after a bubble, then retry and verify realtime bus broadcasts the superseded assistant message
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "Trigger failure then retry",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send message failed: %d %s", resp.StatusCode, raw)
	}
	firstSend := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readAllSSE(t, env.server.URL+"/v1/runs/"+firstSend.RunID+"/stream", token, "")

	listResp1, listRaw1 := env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	if listResp1.StatusCode != http.StatusOK {
		t.Fatalf("list messages failed: %d %s", listResp1.StatusCode, listRaw1)
	}
	var firstAsstID string
	for _, m := range decodeEnvelope[protocol.ListMessagesResponse](t, listRaw1).Data.Messages {
		if m.Role == protocol.MessageRoleAssistant {
			firstAsstID = m.ID
		}
	}
	if firstAsstID == "" {
		t.Fatalf("expected persisted partial bubble before retry")
	}

	// Subscribe to owner's user realtime events channel before calling /retry
	owner, err := env.store.GetUserByEmail(context.Background(), "owner@fairy.test")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	subCtx, cancelSub := context.WithCancel(context.Background())
	defer cancelSub()
	sub, err := env.bus.Subscribe(subCtx, realtime.UserEventsChannel(owner.ID))
	if err != nil {
		t.Fatalf("bus.Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()
	eventsCh := sub.Messages()

	retryResp, retryRaw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages/"+firstSend.UserMessage.ID+"/retry", token, map[string]any{})
	if retryResp.StatusCode != http.StatusCreated {
		t.Fatalf("retry failed: %d %s", retryResp.StatusCode, retryRaw)
	}
	retried := decodeEnvelope[protocol.SendMessageResponse](t, retryRaw).Data
	if retried.UserMessage.ID != firstSend.UserMessage.ID || retried.UserMessage.Seq != firstSend.UserMessage.Seq {
		t.Fatalf("retry must preserve original user message anchor, got %+v vs %+v", retried.UserMessage, firstSend.UserMessage)
	}
	_ = readAllSSE(t, env.server.URL+"/v1/runs/"+retried.RunID+"/stream", token, "")

	var sawSuperseded bool
	deadline := time.After(2 * time.Second)
	for !sawSuperseded {
		select {
		case payload := <-eventsCh:
			var envEvt protocol.UserEventEnvelope
			if json.Unmarshal(payload, &envEvt) != nil {
				continue
			}
			if envEvt.Event != protocol.UserEventMessageCreated {
				continue
			}
			rawData, _ := json.Marshal(envEvt.Data)
			var msgData protocol.MessageCreatedEventData
			if json.Unmarshal(rawData, &msgData) != nil {
				continue
			}
			if msgData.Message.ID == firstAsstID && msgData.Message.Status == protocol.MessageStatusSuperseded {
				sawSuperseded = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for realtime superseded broadcast for failed assistant message %s", firstAsstID)
		}
	}
}
