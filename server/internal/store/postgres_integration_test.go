package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/migrations"
	"github.com/eloxt/fairy/shared/protocol"
)

func makeUnitVector(dim int, firstVal float32) []float32 {
	v := make([]float32, dim)
	v[0] = firstVal
	return v
}

func TestPostgresStore_Integration(t *testing.T) {
	dsn := os.Getenv("FAIRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FAIRY_TEST_DATABASE_URL not set; skipping real PostgreSQL integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	// 1. Migrations must run cleanly and idempotently (0001 + 0002)
	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatalf("migrations.Run 1: %v", err)
	}
	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatalf("migrations.Run 2 (idempotent): %v", err)
	}

	st := store.NewPostgresStore(pool)

	// Create unique test user
	email := "pgit-" + uuid.NewString() + "@fairy.test"
	user, err := st.CreateUser(ctx, store.User{
		Email:        email,
		PasswordHash: "hashed-pw",
		Nickname:     "PG Tester",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// 2. Concurrent EnsureDefaultBot inside parallel transactions (must not hit SQLSTATE 25P02)
	const workers = 6
	botIDs := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			err := st.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
				b, _, e := tx.EnsureDefaultBot(txCtx, user.ID, nil)
				if e != nil {
					return e
				}
				botIDs[idx] = b.ID
				return nil
			})
			errs[idx] = err
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent EnsureDefaultBot worker %d failed: %v", i, e)
		}
		if botIDs[i] == "" || botIDs[i] != botIDs[0] {
			t.Fatalf("concurrent EnsureDefaultBot returned mismatched IDs: %v", botIDs)
		}
	}
	defaultBotID := botIDs[0]
	bots, err := st.ListBots(ctx, user.ID, "")
	if err != nil || len(bots) != 1 {
		t.Fatalf("expected 1 default bot after concurrent EnsureDefaultBot, got len=%d err=%v", len(bots), err)
	}

	// 3. Transactional message creation + UUID active_run_id + rollback leaves zero orphans (P0-1)
	rollbackErr := errors.New("intentional rollback")
	badRunID := uuid.NewString()
	err = st.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		if _, e := tx.CreateMessage(txCtx, store.Message{
			BotID:   defaultBotID,
			UserID:  user.ID,
			Role:    protocol.MessageRoleUser,
			Content: "should roll back",
			Status:  protocol.MessageStatusCompleted,
		}); e != nil {
			return e
		}
		if e := tx.UpdateBotActiveRun(txCtx, user.ID, defaultBotID, &badRunID); e != nil {
			return e
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected intentional rollback error, got %v", err)
	}
	msgsAfterRollback, _, _, err := st.ListMessages(ctx, store.MessageListFilter{
		UserID: user.ID,
		BotID:  defaultBotID,
		Limit:  20,
	})
	if err != nil || len(msgsAfterRollback) != 0 {
		t.Fatalf("expected 0 orphan messages after rollback, got %d err=%v", len(msgsAfterRollback), err)
	}
	if _, err := st.GetBotByActiveRunID(ctx, "not-a-valid-uuid"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetBotByActiveRunID with invalid UUID should return ErrNotFound, got %v", err)
	}

	// Commit valid UUID active_run_id and verify lookup
	activeRunID := uuid.NewString()
	if err := st.UpdateBotActiveRun(ctx, user.ID, defaultBotID, &activeRunID); err != nil {
		t.Fatalf("UpdateBotActiveRun: %v", err)
	}
	foundBot, err := st.GetBotByActiveRunID(ctx, activeRunID)
	if err != nil || foundBot.ID != defaultBotID {
		t.Fatalf("GetBotByActiveRunID mismatch: bot=%+v err=%v", foundBot, err)
	}
	_ = st.UpdateBotActiveRun(ctx, user.ID, defaultBotID, nil)

	// 4. ListMessages accurate hasMoreBefore / hasMoreAfter + SearchMessages JSONB (P1-12)
	var createdMsgs []store.Message
	for i := 1; i <= 5; i++ {
		content := "regular message"
		if i == 3 {
			content = "unique_jsonb_search_token_xyz"
		}
		m, err := st.CreateMessage(ctx, store.Message{
			BotID:   defaultBotID,
			UserID:  user.ID,
			Role:    protocol.MessageRoleUser,
			Content: content,
			Status:  protocol.MessageStatusCompleted,
		})
		if err != nil {
			t.Fatalf("CreateMessage %d: %v", i, err)
		}
		createdMsgs = append(createdMsgs, m)
	}
	// Attach RecallMeta & MemoryEvents JSONB to message 3
	msg3 := createdMsgs[2]
	msg3.RecallMeta = &protocol.RecallMetaDTO{
		Summary:         "Recalled 1 cold memory",
		ColdMemoryCount: 1,
		QuotePairAdded:  true,
	}
	msg3.MemoryEvents = []protocol.MemoryEventDTO{{
		Action:     protocol.MemoryActionCreate,
		Scope:      protocol.MemoryScopeBot,
		RevisionID: uuid.NewString(),
		Summary:    "Saved 1 preference",
		CanRevert:  true,
	}}
	if _, err := st.UpdateMessage(ctx, msg3); err != nil {
		t.Fatalf("UpdateMessage JSONB: %v", err)
	}

	afterSeq := createdMsgs[1].Seq // seq 2 -> returns seq 3, 4
	pageAfter, hasBefore, hasAfter, err := st.ListMessages(ctx, store.MessageListFilter{
		UserID:   user.ID,
		BotID:    defaultBotID,
		AfterSeq: &afterSeq,
		Limit:    2,
	})
	if err != nil || len(pageAfter) != 2 || !hasBefore || !hasAfter {
		t.Fatalf("ListMessages(AfterSeq=2, Limit=2) = len %d hasBefore=%v hasAfter=%v err=%v (want 2, true, true)",
			len(pageAfter), hasBefore, hasAfter, err)
	}

	beforeSeq := createdMsgs[3].Seq // seq 4 -> returns seq 2, 3
	pageBefore, hasBefore, hasAfter, err := st.ListMessages(ctx, store.MessageListFilter{
		UserID:    user.ID,
		BotID:     defaultBotID,
		BeforeSeq: &beforeSeq,
		Limit:     2,
	})
	if err != nil || len(pageBefore) != 2 || !hasBefore || !hasAfter {
		t.Fatalf("ListMessages(BeforeSeq=4, Limit=2) = len %d hasBefore=%v hasAfter=%v err=%v (want 2, true, true)",
			len(pageBefore), hasBefore, hasAfter, err)
	}

	hits, err := st.SearchMessages(ctx, user.ID, &defaultBotID, "unique_jsonb_search_token_xyz", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchMessages failed: len=%d err=%v", len(hits), err)
	}
	if hits[0].Message.RecallMeta == nil || hits[0].Message.RecallMeta.Summary != "Recalled 1 cold memory" {
		t.Fatalf("SearchMessages did not unmarshal RecallMeta JSONB: %+v", hits[0].Message.RecallMeta)
	}
	if len(hits[0].Message.MemoryEvents) != 1 || hits[0].Message.MemoryEvents[0].Summary != "Saved 1 preference" {
		t.Fatalf("SearchMessages did not unmarshal MemoryEvents JSONB: %+v", hits[0].Message.MemoryEvents)
	}

	// 5. Hybrid RRF < 0.8 cosine distance threshold for topic_segments and cold memories (P1-3)
	segClose, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		BotID:       defaultBotID,
		UserID:      user.ID,
		StartSeq:    1,
		EndSeq:      2,
		Summary:     "Close vector segment alpha",
		KeyEntities: []string{"alpha"},
		Embedding:   makeUnitVector(1536, 1.0), // cosine distance = 0.0 < 0.8
		Status:      store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment close: %v", err)
	}
	segFar, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		BotID:       defaultBotID,
		UserID:      user.ID,
		StartSeq:    3,
		EndSeq:      4,
		Summary:     "Far vector segment omega",
		KeyEntities: []string{"omega"},
		Embedding:   makeUnitVector(1536, -1.0), // cosine distance = 2.0 >= 0.8
		Status:      store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment far: %v", err)
	}
	segHits, err := st.SearchTopicSegmentsHybrid(ctx, user.ID, defaultBotID, "zzz_unmatched_fts_term", makeUnitVector(1536, 1.0), 5)
	if err != nil {
		t.Fatalf("SearchTopicSegmentsHybrid: %v", err)
	}
	var sawSegClose, sawSegFar bool
	for _, h := range segHits {
		if h.Segment.ID == segClose.ID {
			sawSegClose = true
		}
		if h.Segment.ID == segFar.ID {
			sawSegFar = true
		}
	}
	if !sawSegClose || sawSegFar {
		t.Fatalf("SearchTopicSegmentsHybrid cosine < 0.8 threshold failed: sawClose=%v sawFar=%v hits=%+v", sawSegClose, sawSegFar, segHits)
	}

	memClose, err := st.CreateMemory(ctx, store.Memory{
		UserID:        user.ID,
		BotID:         &defaultBotID,
		Tier:          protocol.MemoryTierCold,
		Status:        protocol.MemoryStatusActive,
		Content:       "Close cold memory alpha",
		Source:        protocol.MemorySourceAuto,
		Version:       1,
		ContentHash:   "hash-close-" + uuid.NewString(),
		TokenEstimate: 6,
		Embedding:     makeUnitVector(1536, 1.0),
	})
	if err != nil {
		t.Fatalf("CreateMemory close: %v", err)
	}
	memFar, err := st.CreateMemory(ctx, store.Memory{
		UserID:        user.ID,
		BotID:         &defaultBotID,
		Tier:          protocol.MemoryTierCold,
		Status:        protocol.MemoryStatusActive,
		Content:       "Far cold memory omega",
		Source:        protocol.MemorySourceAuto,
		Version:       1,
		ContentHash:   "hash-far-" + uuid.NewString(),
		TokenEstimate: 6,
		Embedding:     makeUnitVector(1536, -1.0),
	})
	if err != nil {
		t.Fatalf("CreateMemory far: %v", err)
	}
	memHits, err := st.SearchColdMemoriesHybrid(ctx, user.ID, &defaultBotID, "zzz_unmatched_fts_term", makeUnitVector(1536, 1.0), time.Now().UTC(), 5)
	if err != nil {
		t.Fatalf("SearchColdMemoriesHybrid: %v", err)
	}
	var sawMemClose, sawMemFar bool
	for _, h := range memHits {
		if h.Memory.ID == memClose.ID {
			sawMemClose = true
		}
		if h.Memory.ID == memFar.ID {
			sawMemFar = true
		}
	}
	if !sawMemClose || sawMemFar {
		t.Fatalf("SearchColdMemoriesHybrid cosine < 0.8 threshold failed: sawClose=%v sawFar=%v hits=%+v", sawMemClose, sawMemFar, memHits)
	}

	// 6. Strict vs Combined Blocklist queries (P1-8)
	_, err = st.CreateBlocklistItem(ctx, store.MemoryBlocklistItem{
		UserID:             user.ID,
		BotID:              nil,
		IntentText:         "global caffeine",
		NormalizedKeywords: []string{"caffeine"},
		IsActive:           true,
	})
	if err != nil {
		t.Fatalf("CreateBlocklistItem global: %v", err)
	}
	_, err = st.CreateBlocklistItem(ctx, store.MemoryBlocklistItem{
		UserID:             user.ID,
		BotID:              &defaultBotID,
		IntentText:         "bot docker",
		NormalizedKeywords: []string{"docker"},
		IsActive:           true,
	})
	if err != nil {
		t.Fatalf("CreateBlocklistItem bot: %v", err)
	}
	strictBotBL, err := st.ListBlocklistItemsStrict(ctx, user.ID, &defaultBotID, true)
	if err != nil || len(strictBotBL) != 1 || strictBotBL[0].BotID == nil {
		t.Fatalf("ListBlocklistItemsStrict(bot) failed: len=%d items=%+v err=%v", len(strictBotBL), strictBotBL, err)
	}
	strictGlobalBL, err := st.ListBlocklistItemsStrict(ctx, user.ID, nil, true)
	if err != nil || len(strictGlobalBL) != 1 || strictGlobalBL[0].BotID != nil {
		t.Fatalf("ListBlocklistItemsStrict(global) failed: len=%d items=%+v err=%v", len(strictGlobalBL), strictGlobalBL, err)
	}
	combinedBL, err := st.ListBlocklistItems(ctx, user.ID, &defaultBotID, true)
	if err != nil || len(combinedBL) != 2 {
		t.Fatalf("ListBlocklistItems(combined) expected 2, got %d err=%v", len(combinedBL), err)
	}

	// 7. UpdateBotExtractCursor persistence (P1-6)
	if err := st.UpdateBotExtractCursor(ctx, user.ID, defaultBotID, 42); err != nil {
		t.Fatalf("UpdateBotExtractCursor: %v", err)
	}
	cursorBot, err := st.GetBotByID(ctx, user.ID, defaultBotID)
	if err != nil || cursorBot.LastExtractedSeq != 42 {
		t.Fatalf("expected LastExtractedSeq=42, got %d err=%v", cursorBot.LastExtractedSeq, err)
	}

	// 8. DeleteBotIsolated cleans bot memory_revisions while preserving global revisions (P2-6)
	customBot, err := st.CreateBot(ctx, store.Bot{
		UserID: user.ID,
		Name:   "DisposableBot",
	})
	if err != nil {
		t.Fatalf("CreateBot custom: %v", err)
	}
	if _, err := st.CreateMemoryRevision(ctx, store.MemoryRevision{
		UserID: user.ID,
		BotID:  nil,
		Action: protocol.MemoryActionCreate,
		Actor:  protocol.MemoryActorUser,
	}); err != nil {
		t.Fatalf("CreateMemoryRevision global: %v", err)
	}
	if _, err := st.CreateMemoryRevision(ctx, store.MemoryRevision{
		UserID: user.ID,
		BotID:  &customBot.ID,
		Action: protocol.MemoryActionCreate,
		Actor:  protocol.MemoryActorUser,
	}); err != nil {
		t.Fatalf("CreateMemoryRevision bot: %v", err)
	}
	if err := st.DeleteBotIsolated(ctx, user.ID, customBot.ID); err != nil {
		t.Fatalf("DeleteBotIsolated: %v", err)
	}
	botRevs, err := st.ListMemoryRevisions(ctx, user.ID, &customBot.ID, 20)
	if err != nil || len(botRevs) != 0 {
		t.Fatalf("expected 0 bot memory_revisions after DeleteBotIsolated, got %d err=%v", len(botRevs), err)
	}
	globalRevs, err := st.ListMemoryRevisions(ctx, user.ID, nil, 20)
	if err != nil || len(globalRevs) == 0 {
		t.Fatalf("expected global memory_revisions preserved, got %d err=%v", len(globalRevs), err)
	}

	// 9. ListModels(enabledOnly=true) & GetDefaultModel exclude provider='embedding' (PM #5)
	embModel, err := st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderEmbedding,
		ProviderModelID: "legacy-pg-emb-" + uuid.NewString(),
		DisplayName:     "Legacy PG Emb",
		ContextWindow:   8192,
		MaxOutputTokens: 1024,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel embedding: %v", err)
	}
	chatModel, err := st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-pg-test-" + uuid.NewString(),
		DisplayName:     "Claude PG Test",
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel chat: %v", err)
	}
	enabledModels, err := st.ListModels(ctx, true)
	if err != nil {
		t.Fatalf("ListModels(true): %v", err)
	}
	for _, m := range enabledModels {
		if m.ID == embModel.ID || m.Provider == protocol.ProviderEmbedding {
			t.Fatalf("ListModels(enabledOnly=true) must exclude provider=embedding, got %+v", m)
		}
	}
	defModel, err := st.GetDefaultModel(ctx)
	if err != nil || defModel == nil || defModel.Provider == protocol.ProviderEmbedding {
		t.Fatalf("GetDefaultModel must return chat model, got %+v err=%v", defModel, err)
	}
	_ = chatModel

	// 10. bg_jobs dedupe + SKIP LOCKED ClaimNextJob + CompleteJob
	dedupeKey := "pg-it-job-" + uuid.NewString()
	now := time.Now().UTC()
	j1, err := st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTTLSweep,
		DedupeKey: dedupeKey,
		Payload:   json.RawMessage(`{}`),
		RunAfter:  now.Add(-time.Second),
	})
	if err != nil {
		t.Fatalf("EnqueueJob 1: %v", err)
	}
	j2, err := st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindTTLSweep,
		DedupeKey: dedupeKey,
		Payload:   json.RawMessage(`{}`),
		RunAfter:  now.Add(-time.Second),
	})
	if err != nil || j2.ID != j1.ID {
		t.Fatalf("EnqueueJob dedupe failed: j1=%s j2=%s err=%v", j1.ID, j2.ID, err)
	}
	claimed, err := st.ClaimNextJob(ctx, now)
	if err != nil || claimed == nil || claimed.ID != j1.ID {
		t.Fatalf("ClaimNextJob failed: claimed=%+v err=%v", claimed, err)
	}
	if err := st.CompleteJob(ctx, claimed.ID); err != nil {
		t.Fatalf("CompleteJob: %v", err)
	}

	// 11. PRD v1.6 bot_sections CRUD, ordering, ON DELETE SET NULL invariant, and bot_section sync_events
	secA, err := st.CreateBotSection(ctx, store.BotSection{
		UserID:    user.ID,
		Name:      "PG Work",
		SortOrder: 0,
	})
	if err != nil {
		t.Fatalf("CreateBotSection A: %v", err)
	}
	secB, err := st.CreateBotSection(ctx, store.BotSection{
		UserID:    user.ID,
		Name:      "PG Study",
		SortOrder: 1,
	})
	if err != nil {
		t.Fatalf("CreateBotSection B: %v", err)
	}
	if _, err := st.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     user.ID,
		EntityType: protocol.SyncEntityBotSection,
		EntityID:   secA.ID,
		Op:         protocol.SyncOpUpsert,
		Payload:    []byte(`{"name":"PG Work"}`),
	}); err != nil {
		t.Fatalf("AppendSyncEvent(bot_section): %v", err)
	}
	secBotA, err := st.CreateBot(ctx, store.Bot{
		UserID:      user.ID,
		Name:        "PG Section Bot A",
		Avatar:      "terminal",
		AvatarColor: "sky",
		SectionID:   &secA.ID,
		SortOrder:   0,
	})
	if err != nil {
		t.Fatalf("CreateBot in secA: %v", err)
	}
	secBotB, err := st.CreateBot(ctx, store.Bot{
		UserID:      user.ID,
		Name:        "PG Section Bot B",
		Avatar:      "book",
		AvatarColor: "violet",
		SectionID:   &secB.ID,
		SortOrder:   0,
	})
	if err != nil {
		t.Fatalf("CreateBot in secB: %v", err)
	}

	// Store-level DeleteBotSection ungroups secBotA without deleting it.
	ungrouped, err := st.DeleteBotSection(ctx, user.ID, secA.ID)
	if err != nil || len(ungrouped) != 1 || ungrouped[0].ID != secBotA.ID || ungrouped[0].SectionID != nil {
		t.Fatalf("DeleteBotSection mismatch: ungrouped=%+v err=%v", ungrouped, err)
	}
	stillThereA, err := st.GetBotByID(ctx, user.ID, secBotA.ID)
	if err != nil || stillThereA.SectionID != nil {
		t.Fatalf("expected secBotA preserved with section_id=NULL, got %+v err=%v", stillThereA, err)
	}

	// Direct SQL DELETE on bot_sections MUST ALSO trigger DB-level ON DELETE SET NULL (never cascade-delete bot).
	if _, err := pool.Exec(ctx, `DELETE FROM bot_sections WHERE id = $1::uuid`, secB.ID); err != nil {
		t.Fatalf("raw DELETE FROM bot_sections: %v", err)
	}
	stillThereB, err := st.GetBotByID(ctx, user.ID, secBotB.ID)
	if err != nil || stillThereB.SectionID != nil {
		t.Fatalf("expected DB ON DELETE SET NULL to keep secBotB with section_id=NULL, got %+v err=%v", stillThereB, err)
	}
}

func TestRedisRealtime_Integration(t *testing.T) {
	redisURL := os.Getenv("FAIRY_TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("FAIRY_TEST_REDIS_URL not set; skipping real Redis integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := realtime.NewRedisClient(redisURL)
	if err != nil {
		t.Fatalf("NewRedisClient: %v", err)
	}
	defer client.Close()

	bus := realtime.NewRedisBus(client)
	cache := realtime.NewRedisStateCache(client)

	// 1. Pub/Sub delivery
	chName := "fairy:test:ch:" + uuid.NewString()
	sub, err := bus.Subscribe(ctx, chName)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	if err := bus.Publish(ctx, chName, []byte("hello-redis")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case msg := <-sub.Messages():
		if string(msg) != "hello-redis" {
			t.Fatalf("unexpected pubsub payload: %q", string(msg))
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Redis Pub/Sub message")
	}

	// 2. AuthState cache
	uid := uuid.NewString()
	if err := cache.SetAuthState(ctx, realtime.AuthState{UserID: uid, Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 3}, time.Minute); err != nil {
		t.Fatalf("SetAuthState: %v", err)
	}
	as, ok, err := cache.GetAuthState(ctx, uid)
	if err != nil || !ok || as == nil || as.Status != protocol.UserStatusActive || as.TokenVersion != 3 {
		t.Fatalf("GetAuthState mismatch: as=%+v ok=%v err=%v", as, ok, err)
	}

	// 3. BotRunLock single-flight
	botID := uuid.NewString()
	runID := uuid.NewString()
	acquired, err := cache.AcquireBotRunLock(ctx, botID, runID, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("TryAcquireBotRunLock 1: acquired=%v err=%v", acquired, err)
	}
	acquired2, err := cache.AcquireBotRunLock(ctx, botID, uuid.NewString(), time.Minute)
	if err != nil || acquired2 {
		t.Fatalf("TryAcquireBotRunLock 2 must fail while locked: acquired=%v err=%v", acquired2, err)
	}
	if err := cache.ReleaseBotRunLock(ctx, botID, runID); err != nil {
		t.Fatalf("ReleaseBotRunLock: %v", err)
	}

	// 4. RateLimit counter
	rlKey := "rl:" + uuid.NewString()
	for i := 1; i <= 3; i++ {
		allowed, _, err := cache.AllowRateLimit(ctx, rlKey, 2, time.Minute)
		if err != nil {
			t.Fatalf("AllowRateLimit %d: %v", i, err)
		}
		if i <= 2 && !allowed {
			t.Fatalf("attempt %d should be allowed", i)
		}
		if i == 3 && allowed {
			t.Fatalf("attempt 3 should be rate limited")
		}
	}

	// 5. Cross-instance RunMeta & BufferedRunEvent replay with afterID (P1-7)
	meta := realtime.RunMeta{
		RunID:    runID,
		UserID:   uid,
		BotID:    botID,
		Finished: false,
	}
	if err := cache.SetRunMeta(ctx, meta, time.Minute); err != nil {
		t.Fatalf("SetRunMeta: %v", err)
	}
	gotMeta, ok, err := cache.GetRunMeta(ctx, runID)
	if err != nil || !ok || gotMeta.UserID != uid || gotMeta.BotID != botID {
		t.Fatalf("GetRunMeta mismatch: meta=%+v ok=%v err=%v", gotMeta, ok, err)
	}
	for i := int64(1); i <= 3; i++ {
		if err := cache.AppendRunEvent(ctx, runID, realtime.BufferedRunEvent{
			ID:    i,
			Event: string(protocol.SSEEventDelta),
			Data:  map[string]any{"seq": i},
		}, time.Minute); err != nil {
			t.Fatalf("AppendRunEvent %d: %v", i, err)
		}
	}
	replayed, err := cache.ListRunEvents(ctx, runID, 1)
	if err != nil || len(replayed) != 2 || replayed[0].ID != 2 || replayed[1].ID != 3 {
		t.Fatalf("ListRunEvents(afterID=1) mismatch: %+v err=%v", replayed, err)
	}
}

func TestPostgres_V213_ConversationSearchLexicalAndHybrid(t *testing.T) {
	dsn := os.Getenv("FAIRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FAIRY_TEST_DATABASE_URL not set; skipping real PostgreSQL V2.13 integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatalf("migrations.Run: %v", err)
	}
	st := store.NewPostgresStore(pool)

	userA, err := st.CreateUser(ctx, store.User{
		Email: "pgv213-a-" + uuid.NewString() + "@fairy.test", PasswordHash: "x", Nickname: "UserA",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser A: %v", err)
	}
	userB, err := st.CreateUser(ctx, store.User{
		Email: "pgv213-b-" + uuid.NewString() + "@fairy.test", PasswordHash: "x", Nickname: "UserB",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser B: %v", err)
	}

	botFairy, err := st.CreateBot(ctx, store.Bot{UserID: userA.ID, Name: "Fairy"})
	if err != nil {
		t.Fatalf("CreateBot Fairy: %v", err)
	}
	botCoder, err := st.CreateBot(ctx, store.Bot{UserID: userA.ID, Name: "编程助手"})
	if err != nil {
		t.Fatalf("CreateBot Coder: %v", err)
	}
	botOther, err := st.CreateBot(ctx, store.Bot{UserID: userB.ID, Name: "Fairy"})
	if err != nil {
		t.Fatalf("CreateBot UserB: %v", err)
	}

	mFairy, err := st.CreateMessage(ctx, store.Message{
		BotID: botFairy.ID, UserID: userA.ID, Role: protocol.MessageRoleUser,
		Content: "我们在 Fairy 讨论了 Redis 连接池参数", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mFairy: %v", err)
	}
	mCoder, err := st.CreateMessage(ctx, store.Message{
		BotID: botCoder.ID, UserID: userA.ID, Role: protocol.MessageRoleAssistant,
		Content: "order-gateway 报错 ERR_CONN_RESET 与 Redis 连接池配置有关", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mCoder: %v", err)
	}
	mUserB, err := st.CreateMessage(ctx, store.Message{
		BotID: botOther.ID, UserID: userB.ID, Role: protocol.MessageRoleUser,
		Content: "用户 B 的私有 Redis 连接池与 ERR_CONN_RESET 记录", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mUserB: %v", err)
	}

	now := time.Now().UTC()
	segCoder, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		BotID: botCoder.ID, UserID: userA.ID, StartSeq: 1, EndSeq: 1,
		Summary:     "排查 order-gateway ERR_CONN_RESET 连接池问题",
		KeyEntities: []string{"ERR_CONN_RESET", "Redis"},
		Embedding:   makeUnitVector(1536, 1.0),
		Status:      store.TopicSegmentClosed,
		EndedAt:     &now,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment segCoder: %v", err)
	}

	// 1. Default bot-scoped search returns only Fairy.
	scoped, err := st.SearchConversationMessages(ctx, store.ConversationMessageSearchFilter{
		UserID: userA.ID, BotID: &botFairy.ID, Query: "Redis 连接池", Limit: 7,
	})
	if err != nil || len(scoped) != 1 || scoped[0].Message.ID != mFairy.ID {
		t.Fatalf("expected only mFairy in bot-scoped PG search, got %+v err=%v", scoped, err)
	}

	// 2. Cross-bot search returns Fairy + Coder and zero UserB rows.
	allHits, err := st.SearchConversationMessages(ctx, store.ConversationMessageSearchFilter{
		UserID: userA.ID, BotID: nil, Query: "Redis 连接池", Limit: 7,
	})
	if err != nil || len(allHits) != 2 {
		t.Fatalf("expected 2 cross-bot PG hits for UserA, got %+v err=%v", allHits, err)
	}
	for _, h := range allHits {
		if h.Message.UserID != userA.ID || h.Message.ID == mUserB.ID {
			t.Fatalf("PG cross-tenant leak detected: %+v", h)
		}
	}

	// 3. Hybrid topic segment recall finds segCoder with BotName="编程助手".
	segHits, err := st.SearchConversationTopicSegments(ctx, store.ConversationSegmentSearchFilter{
		UserID: userA.ID, BotID: nil, Query: "ERR_CONN_RESET", QueryVec: makeUnitVector(1536, 1.0), TopK: 5,
	})
	if err != nil || len(segHits) != 1 || segHits[0].Segment.ID != segCoder.ID || segHits[0].BotName != "编程助手" {
		t.Fatalf("expected segCoder from PG hybrid search, got %+v err=%v", segHits, err)
	}

	// 4. Cross-tenant GetActiveMessageForConversationSearch must return ErrNotFound.
	if _, _, err := st.GetActiveMessageForConversationSearch(ctx, userA.ID, mUserB.ID, store.ConversationMessageExclusion{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for UserB message, got %v", err)
	}

	// 5. Same-tenant GetActiveMessageForConversationSearch succeeds for mCoder.
	gotMsg, gotBotName, err := st.GetActiveMessageForConversationSearch(ctx, userA.ID, mCoder.ID, store.ConversationMessageExclusion{})
	if err != nil || gotMsg.ID != mCoder.ID || gotBotName != "编程助手" {
		t.Fatalf("expected mCoder with BotName=编程助手, got msg=%+v bot=%q err=%v", gotMsg, gotBotName, err)
	}

	// 6. R1 [P1-1][P2-9]: Wildcard queries ("%", "_", "5%", "\") must NOT match arbitrary rows (0 false hits)
	// and must match literal occurrences accurately.
	mWildcard, err := st.CreateMessage(ctx, store.Message{
		BotID: botFairy.ID, UserID: userA.ID, Role: protocol.MessageRoleUser,
		Content: `折扣 5% 且路径 C:\logs\app_prod`, Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mWildcard: %v", err)
	}
	mPlainFive, err := st.CreateMessage(ctx, store.Message{
		BotID: botFairy.ID, UserID: userA.ID, Role: protocol.MessageRoleAssistant,
		Content: "第 5 天任务全部完成，没有任何符号", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mPlainFive: %v", err)
	}
	for _, wq := range []string{"%", "_", "5%", `\`} {
		wHits, err := st.SearchConversationMessages(ctx, store.ConversationMessageSearchFilter{
			UserID: userA.ID, BotID: &botFairy.ID, Query: wq, Limit: 10,
		})
		if err != nil {
			t.Fatalf("PG wildcard search(%q): %v", wq, err)
		}
		if len(wHits) != 1 || wHits[0].Message.ID != mWildcard.ID {
			t.Fatalf("PG wildcard %q expected only mWildcard (0 false hits), got %+v", wq, wHits)
		}
	}

	// 7. Date range filtering on PG messages and topic segments.
	futureFrom := time.Now().UTC().Add(2 * time.Hour)
	futureMsgs, err := st.SearchConversationMessages(ctx, store.ConversationMessageSearchFilter{
		UserID: userA.ID, Query: "Redis", From: &futureFrom, Limit: 10,
	})
	if err != nil || len(futureMsgs) != 0 {
		t.Fatalf("expected 0 messages after futureFrom, got %+v err=%v", futureMsgs, err)
	}
	futureSegs, err := st.SearchConversationTopicSegments(ctx, store.ConversationSegmentSearchFilter{
		UserID: userA.ID, Query: "ERR_CONN_RESET", From: &futureFrom, TopK: 5,
	})
	if err != nil || len(futureSegs) != 0 {
		t.Fatalf("expected 0 segments after futureFrom, got %+v err=%v", futureSegs, err)
	}

	// 8. Adjacent messages & segment sample messages (head/tail + startSeq > endSeq short-circuit).
	before, after, err := st.ListAdjacentConversationMessages(ctx, store.AdjacentConversationMessagesRequest{
		UserID: userA.ID, BotID: botFairy.ID, AnchorSeq: mWildcard.Seq, BeforeCount: 2, AfterCount: 2,
	})
	if err != nil || len(before) != 1 || before[0].ID != mFairy.ID || len(after) != 1 || after[0].ID != mPlainFive.ID {
		t.Fatalf("PG adjacent mismatch: before=%+v after=%+v err=%v", before, after, err)
	}
	samples, err := st.ListConversationSegmentSampleMessages(ctx, userA.ID, botFairy.ID, mFairy.Seq, mPlainFive.Seq, 1, 1, store.ConversationMessageExclusion{})
	if err != nil || len(samples) != 2 || samples[0].ID != mFairy.ID || samples[1].ID != mPlainFive.ID {
		t.Fatalf("PG segment samples mismatch: %+v err=%v", samples, err)
	}
	emptySamples, err := st.ListConversationSegmentSampleMessages(ctx, userA.ID, botFairy.ID, 10, 5, 3, 3, store.ConversationMessageExclusion{})
	if err != nil || len(emptySamples) != 0 {
		t.Fatalf("PG sample short-circuit expected empty, got %+v err=%v", emptySamples, err)
	}

	// 9. Soft-deleted bot isolation: deleted bot's messages and closed segments must vanish from search and expand.
	if _, err := pool.Exec(ctx, `UPDATE bots SET deleted_at = NOW() WHERE id = $1::uuid`, botCoder.ID); err != nil {
		t.Fatalf("soft-delete botCoder: %v", err)
	}
	afterDelMsgs, err := st.SearchConversationMessages(ctx, store.ConversationMessageSearchFilter{
		UserID: userA.ID, Query: "ERR_CONN_RESET", Limit: 10,
	})
	if err != nil || len(afterDelMsgs) != 0 {
		t.Fatalf("deleted bot messages leaked in PG search: %+v err=%v", afterDelMsgs, err)
	}
	afterDelSegs, err := st.SearchConversationTopicSegments(ctx, store.ConversationSegmentSearchFilter{
		UserID: userA.ID, Query: "ERR_CONN_RESET", QueryVec: makeUnitVector(1536, 1.0), TopK: 5,
	})
	if err != nil || len(afterDelSegs) != 0 {
		t.Fatalf("deleted bot segments leaked in PG search: %+v err=%v", afterDelSegs, err)
	}
	if _, _, err := st.GetActiveMessageForConversationSearch(ctx, userA.ID, mCoder.ID, store.ConversationMessageExclusion{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for deleted bot message expand, got %v", err)
	}
	if _, _, err := st.GetClosedTopicSegmentForConversationSearch(ctx, userA.ID, segCoder.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for deleted bot segment expand, got %v", err)
	}
}

func TestPostgres_V214_PendingCompactionAndOwnershipFilter(t *testing.T) {
	dsn := os.Getenv("FAIRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FAIRY_TEST_DATABASE_URL not set; skipping real PostgreSQL V2.14 integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	// 1. Double-run migration idempotency (specifically exercising 0021_v214_context_polishing.sql).
	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatalf("migrations.Run #1: %v", err)
	}
	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatalf("migrations.Run #2 (idempotency): %v", err)
	}
	st := store.NewPostgresStore(pool)

	userA, err := st.CreateUser(ctx, store.User{
		Email: "pgv214-a-" + uuid.NewString() + "@fairy.test", PasswordHash: "x", Nickname: "UserA",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser A: %v", err)
	}
	userB, err := st.CreateUser(ctx, store.User{
		Email: "pgv214-b-" + uuid.NewString() + "@fairy.test", PasswordHash: "x", Nickname: "UserB",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser B: %v", err)
	}
	botA1, err := st.CreateBot(ctx, store.Bot{UserID: userA.ID, Name: "BotA1"})
	if err != nil {
		t.Fatalf("CreateBot A1: %v", err)
	}
	botA2, err := st.CreateBot(ctx, store.Bot{UserID: userA.ID, Name: "BotA2"})
	if err != nil {
		t.Fatalf("CreateBot A2: %v", err)
	}
	botB1, err := st.CreateBot(ctx, store.Bot{UserID: userB.ID, Name: "BotB1"})
	if err != nil {
		t.Fatalf("CreateBot B1: %v", err)
	}

	// 2. Pending compaction CAS + cross-tenant isolation + ClearPendingCompaction.
	t0 := time.Now().UTC().Truncate(time.Second)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:   userA.ID,
		BotID:    botA1.ID,
		StartSeq: 1,
		EndSeq:   20,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// Wrong tenant/bot rejected.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userB.ID, botA1.ID, seg.ID, 0, 10, "stolen", t0); err != nil || ok {
		t.Fatalf("cross-user pending write must fail: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA.ID, botA2.ID, seg.ID, 0, 10, "wrong-bot", t0); err != nil || ok {
		t.Fatalf("cross-bot pending write must fail: ok=%v err=%v", ok, err)
	}
	// Monotonic pending write & stale seq rejection.
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA.ID, botA1.ID, seg.ID, 0, 10, "pending-v1", t0); err != nil || !ok {
		t.Fatalf("pending write v1: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, userA.ID, botA1.ID, seg.ID, 0, 8, "stale", t0); err != nil || ok {
		t.Fatalf("stale pending write must fail: ok=%v err=%v", ok, err)
	}
	// Partial ClearPendingCompaction with minAffectedSeq > 10 preserves pending.
	if err := st.ClearPendingCompaction(ctx, userA.ID, botA1.ID, seg.ID, 11); err != nil {
		t.Fatalf("ClearPendingCompaction(11): %v", err)
	}
	got, err := st.GetTopicSegmentByID(ctx, userA.ID, seg.ID)
	if err != nil || got.PendingCompactedThroughSeq != 10 {
		t.Fatalf("expected pending preserved after ClearPendingCompaction(11): %+v err=%v", got, err)
	}
	// Atomic CAS promotion.
	promoted, ok, err := st.PromotePendingCompactionAtomic(ctx, userA.ID, botA1.ID, seg.ID, 10, store.CompactionStateVerify)
	if err != nil || !ok {
		t.Fatalf("PromotePendingCompactionAtomic: ok=%v err=%v", ok, err)
	}
	if promoted.CompactedThroughSeq != 10 || promoted.CompactionSummary != "pending-v1" || promoted.PendingCompactedThroughSeq != 0 || promoted.CompactionState != store.CompactionStateVerify {
		t.Fatalf("unexpected promoted segment: %+v", promoted)
	}
	// Replay promotion must return ok=false.
	if _, ok2, err2 := st.PromotePendingCompactionAtomic(ctx, userA.ID, botA1.ID, seg.ID, 10, store.CompactionStateVerify); err2 != nil || ok2 {
		t.Fatalf("double promote must fail: ok=%v err=%v", ok2, err2)
	}

	// 3. FilterOwnedMessageIDs & FilterOwnedAttachmentIDs cross-tenant / cross-bot / carrier / forged-UUID isolation.
	mOwnActive, err := st.CreateMessage(ctx, store.Message{
		BotID: botA1.ID, UserID: userA.ID, Role: protocol.MessageRoleUser,
		Content: "own active message", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mOwnActive: %v", err)
	}
	mOwnSuperseded, err := st.CreateMessage(ctx, store.Message{
		BotID: botA1.ID, UserID: userA.ID, Role: protocol.MessageRoleAssistant,
		Content: "superseded", Status: protocol.MessageStatusSuperseded,
	})
	if err != nil {
		t.Fatalf("CreateMessage mOwnSuperseded: %v", err)
	}
	mOwnEmptyCarrier, err := st.CreateMessage(ctx, store.Message{
		BotID: botA1.ID, UserID: userA.ID, Role: protocol.MessageRoleAssistant,
		Content: "   ", IsCarrier: true, Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mOwnEmptyCarrier: %v", err)
	}
	mOtherBot, err := st.CreateMessage(ctx, store.Message{
		BotID: botA2.ID, UserID: userA.ID, Role: protocol.MessageRoleUser,
		Content: "other bot", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mOtherBot: %v", err)
	}
	mOtherUser, err := st.CreateMessage(ctx, store.Message{
		BotID: botB1.ID, UserID: userB.ID, Role: protocol.MessageRoleUser,
		Content: "other tenant secret", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage mOtherUser: %v", err)
	}

	ownedMsgs, err := st.FilterOwnedMessageIDs(ctx, userA.ID, botA1.ID, []string{
		mOwnActive.ID, mOwnSuperseded.ID, mOwnEmptyCarrier.ID, mOtherBot.ID, mOtherUser.ID, "not-a-uuid", "'; DROP TABLE messages;--",
	})
	if err != nil {
		t.Fatalf("FilterOwnedMessageIDs: %v", err)
	}
	if len(ownedMsgs) != 1 {
		t.Fatalf("expected exactly 1 owned active message, got %+v", ownedMsgs)
	}
	if _, ok := ownedMsgs[mOwnActive.ID]; !ok {
		t.Fatalf("expected mOwnActive.ID=%q in ownedMsgs, got %+v", mOwnActive.ID, ownedMsgs)
	}

	attOwn, err := st.CreateAttachment(ctx, store.Attachment{
		UserID: userA.ID, BotID: botA1.ID, MessageID: &mOwnActive.ID,
		Filename: "own.pdf", MIMEType: "application/pdf", SizeBytes: 42,
		Kind: protocol.AttachmentKindDocument, Status: protocol.AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("CreateAttachment attOwn: %v", err)
	}
	attOtherBot, err := st.CreateAttachment(ctx, store.Attachment{
		UserID: userA.ID, BotID: botA2.ID, MessageID: &mOtherBot.ID,
		Filename: "bot2.pdf", MIMEType: "application/pdf", SizeBytes: 42,
		Kind: protocol.AttachmentKindDocument, Status: protocol.AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("CreateAttachment attOtherBot: %v", err)
	}
	attOtherUser, err := st.CreateAttachment(ctx, store.Attachment{
		UserID: userB.ID, BotID: botB1.ID, MessageID: &mOtherUser.ID,
		Filename: "secret.pdf", MIMEType: "application/pdf", SizeBytes: 42,
		Kind: protocol.AttachmentKindDocument, Status: protocol.AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("CreateAttachment attOtherUser: %v", err)
	}

	ownedAtts, err := st.FilterOwnedAttachmentIDs(ctx, userA.ID, botA1.ID, []string{
		attOwn.ID, attOtherBot.ID, attOtherUser.ID, "forged-non-uuid",
	})
	if err != nil {
		t.Fatalf("FilterOwnedAttachmentIDs: %v", err)
	}
	if len(ownedAtts) != 1 {
		t.Fatalf("expected exactly 1 owned attachment, got %+v", ownedAtts)
	}
	if _, ok := ownedAtts[attOwn.ID]; !ok {
		t.Fatalf("expected attOwn.ID=%q in ownedAtts, got %+v", attOwn.ID, ownedAtts)
	}
}
