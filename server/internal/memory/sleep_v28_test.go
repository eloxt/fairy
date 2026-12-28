package memory

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type failingEmbedder struct {
	err error
}

func (f failingEmbedder) Embed(_ context.Context, _ llm.EmbedRequest) (llm.EmbedResponse, error) {
	return llm.EmbedResponse{}, f.err
}

type failCreateMemoryStore struct {
	store.Store
	failErr error
}

func (s *failCreateMemoryStore) InTx(ctx context.Context, fn func(ctx context.Context, tx store.Store) error) error {
	return s.Store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		return fn(txCtx, &failCreateMemoryStore{Store: tx, failErr: s.failErr})
	})
}

func (s *failCreateMemoryStore) CreateMemory(_ context.Context, _ store.Memory) (store.Memory, error) {
	return store.Memory{}, s.failErr
}

func TestSleepConsolidator_V28TemporalMediationSkipsL2AutoMerge(t *testing.T) {
	ctx := context.Background()
	fake := llm.NewFakeProvider(llm.FakeStreamStep{
		// L3 LLM mediation explicitly keeps both distinct dated events.
		Chunks: []string{`{"actions":[{"op":"keep","source_ids":["m-date-1"]},{"op":"keep","source_ids":["m-date-2"]}]}`},
		Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 30},
	})
	st, _, sc, _, u, _ := setupSleepTestEnv(t, fake)
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)

	// Two memories with cosine > 0.99 (above L2 0.95 auto-merge threshold) but distinct dates!
	m1, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-date-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "2026-12-10 下午去北京开项目评审会", MemoryKind: store.MemoryKindEpisodic,
		Embedding: []float32{0.995, 0.099, 0, 0, 0, 0, 0, 0}, TokenEstimate: 15, Version: 1,
	})
	m2, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-date-2", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "2026-12-15 下午去北京开项目评审会", MemoryKind: store.MemoryKindEpisodic,
		Embedding: []float32{0.994, 0.109, 0, 0, 0, 0, 0, 0}, TokenEstimate: 15, Version: 1,
	})

	if !RequiresTemporalMediation([]store.Memory{m1, m2}) {
		t.Fatalf("expected RequiresTemporalMediation to return true for dated/episodic pair")
	}

	run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	if run.ArchivedSimilarity != 0 {
		t.Fatalf("expected L2 to skip blind auto-merge on dated memories, got ArchivedSimilarity=%d", run.ArchivedSimilarity)
	}
	if run.LLMCalls != 1 {
		t.Fatalf("expected cluster to be deferred to L3 LLM mediation (1 call), got %d", run.LLMCalls)
	}

	got1, _ := st.GetMemoryByID(ctx, u.ID, m1.ID)
	got2, _ := st.GetMemoryByID(ctx, u.ID, m2.ID)
	if got1.Tier != protocol.MemoryTierHot || got2.Tier != protocol.MemoryTierHot {
		t.Fatalf("expected both distinct dated events preserved in hot tier, got m1=%s m2=%s", got1.Tier, got2.Tier)
	}
}

func TestSleepConsolidator_V28Layer3SupersedeVersionChain(t *testing.T) {
	ctx := context.Background()
	fake := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{`{"actions":[{"op":"supersede","source_ids":["m-city-old","m-city-new"],"content":"用户目前已从北京搬到上海浦东新区居住"}]}`},
		Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 40},
	})
	st, _, sc, _, u, _ := setupSleepTestEnv(t, fake)
	now := time.Date(2026, 12, 28, 3, 10, 0, 0, time.UTC)

	oldTime := now.AddDate(0, -3, 0)
	newTime := now.AddDate(0, 0, -2)
	mOld, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-city-old", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户以前住在北京海淀区", MemoryKind: store.MemoryKindProfile,
		Embedding: []float32{0.99, 0.14, 0, 0, 0, 0, 0, 0}, TokenEstimate: 12, Version: 1,
		CreatedAt: oldTime, UpdatedAt: oldTime, ValidFrom: oldTime,
	})
	mNew, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-city-new", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户现在搬到了上海浦东新区", MemoryKind: store.MemoryKindProfile,
		Embedding: []float32{0.985, 0.17, 0, 0, 0, 0, 0, 0}, TokenEstimate: 12, Version: 1,
		CreatedAt: newTime, UpdatedAt: newTime, ValidFrom: newTime,
	})

	run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser supersede: %v", err)
	}
	if run.ArchivedSimilarity != 0 || run.SynthesizedCount != 1 {
		t.Fatalf("expected L2 skip + L3 supersede synthesis, got %+v", run)
	}

	gotOld, _ := st.GetMemoryByID(ctx, u.ID, mOld.ID)
	if gotOld.Status != protocol.MemoryStatusSuperseded || gotOld.ValidUntil == nil || gotOld.SupersededBy == nil || gotOld.Tier != protocol.MemoryTierCold {
		t.Fatalf("expected old memory transitioned to superseded cold version, got %+v", gotOld)
	}
	created, err := st.GetMemoryByID(ctx, u.ID, *gotOld.SupersededBy)
	if err != nil {
		t.Fatalf("GetMemoryByID(new superseded version): %v", err)
	}
	if created.Status != protocol.MemoryStatusActive || created.Tier != protocol.MemoryTierHot ||
		created.FactGroupID != gotOld.FactGroupID || created.MemoryKind != store.MemoryKindProfile ||
		created.SearchTokens == "" {
		t.Fatalf("unexpected evolved active memory: %+v", created)
	}
	gotExtra, _ := st.GetMemoryByID(ctx, u.ID, mNew.ID)
	if gotExtra.Tier != protocol.MemoryTierCold || gotExtra.MergedIntoID == nil || *gotExtra.MergedIntoID != created.ID {
		t.Fatalf("expected redundant second source archived into evolved memory, got %+v", gotExtra)
	}
}

func TestSleepConsolidator_V28WriteBeforeArchive_EmbedFailAndCreateFailZeroLoss(t *testing.T) {
	ctx := context.Background()

	t.Run("PM-508 embedding failure preserves sources intact", func(t *testing.T) {
		fake := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{`{"actions":[{"op":"merge","source_ids":["m-emb-1","m-emb-2"],"content":"用户喜欢喝黑咖啡"}]}`},
			Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 20},
		})
		st, _, sc, _, u, _ := setupSleepTestEnv(t, fake)
		sc.router.SetEmbedder(failingEmbedder{err: errors.New("embedding service 503")})
		now := time.Date(2026, 12, 28, 3, 20, 0, 0, time.UTC)

		m1, _ := st.CreateMemory(ctx, store.Memory{
			ID: "m-emb-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
			Content: "用户喜欢喝黑咖啡", Embedding: []float32{1, 0, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
		})
		m2, _ := st.CreateMemory(ctx, store.Memory{
			ID: "m-emb-2", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
			Content: "用户早上偏爱纯美式黑咖啡", Embedding: []float32{0.85, 0.526, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
		})

		run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
		if err != nil {
			t.Fatalf("RunForUser: %v", err)
		}
		if run.SynthesizedCount != 0 || run.ArchivedLLM != 0 {
			t.Fatalf("expected zero merges when embedding fails, got %+v", run)
		}
		got1, _ := st.GetMemoryByID(ctx, u.ID, m1.ID)
		got2, _ := st.GetMemoryByID(ctx, u.ID, m2.ID)
		if got1.Tier != protocol.MemoryTierHot || got2.Tier != protocol.MemoryTierHot {
			t.Fatalf("sources must remain untouched in hot tier on embedding failure, got %s %s", got1.Tier, got2.Tier)
		}
	})

	t.Run("CreateMemory failure rolls back with zero source loss", func(t *testing.T) {
		fake := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{`{"actions":[{"op":"merge","source_ids":["m-wba-1","m-wba-2"],"content":"用户偏爱 Go 语言开发"}]}`},
			Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 20},
		})
		st, _, sc, _, u, _ := setupSleepTestEnv(t, fake)
		now := time.Date(2026, 12, 28, 3, 25, 0, 0, time.UTC)

		m1, _ := st.CreateMemory(ctx, store.Memory{
			ID: "m-wba-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
			Content: "用户喜欢用 Go 写后端", Embedding: []float32{1, 0, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
		})
		m2, _ := st.CreateMemory(ctx, store.Memory{
			ID: "m-wba-2", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
			Content: "用户主力后端编程语言是 Golang", Embedding: []float32{0.85, 0.526, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
		})

		// Inject CreateMemory failure only for the sleep consolidator store reference.
		sc.store = &failCreateMemoryStore{Store: st, failErr: errors.New("injected DB write failure")}

		run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
		if err != nil {
			t.Fatalf("RunForUser: %v", err)
		}
		if run.SynthesizedCount != 0 || run.ArchivedLLM != 0 {
			t.Fatalf("expected zero merges when CreateMemory fails, got %+v", run)
		}
		got1, _ := st.GetMemoryByID(ctx, u.ID, m1.ID)
		got2, _ := st.GetMemoryByID(ctx, u.ID, m2.ID)
		if got1.Tier != protocol.MemoryTierHot || got2.Tier != protocol.MemoryTierHot {
			t.Fatalf("Write-Before-Archive violated: sources must remain hot on CreateMemory error, got %s %s", got1.Tier, got2.Tier)
		}
	})
}

func TestSleepConsolidator_V28ProceduralBucketIsolationAndSupersededSkip(t *testing.T) {
	ctx := context.Background()
	st, _, sc, _, u, _ := setupSleepTestEnv(t, nil)
	now := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)

	// Identical content & identical embedding, but one is procedural and one is semantic:
	// MUST NEVER merge across procedural boundary!
	vec := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	mProc, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-proc-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "回答保持精简并优先给代码", MemoryKind: store.MemoryKindProcedural,
		Embedding: vec, TokenEstimate: 10, Version: 1,
	})
	mSem, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-sem-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "回答保持精简并优先给代码", MemoryKind: store.MemoryKindSemantic,
		Embedding: vec, TokenEstimate: 10, Version: 1,
	})

	// Superseded/historical memory with valid_until != nil must be completely ignored by sleep.
	vu := now.Add(-24 * time.Hour)
	mSup, _ := st.CreateMemory(ctx, store.Memory{
		ID: "m-sup-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusSuperseded,
		Content: "回答保持精简并优先给代码", MemoryKind: store.MemoryKindSemantic,
		ValidUntil: &vu, Embedding: vec, TokenEstimate: 10, Version: 1,
	})

	run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
	if err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	if run.ArchivedExact != 0 || run.ArchivedSimilarity != 0 {
		t.Fatalf("expected zero cross-kind or superseded merges, got %+v", run)
	}

	gotProc, _ := st.GetMemoryByID(ctx, u.ID, mProc.ID)
	gotSem, _ := st.GetMemoryByID(ctx, u.ID, mSem.ID)
	gotSup, _ := st.GetMemoryByID(ctx, u.ID, mSup.ID)
	if gotProc.Tier != protocol.MemoryTierHot || gotSem.Tier != protocol.MemoryTierHot {
		t.Fatalf("procedural and semantic memories must stay isolated, got proc=%s sem=%s", gotProc.Tier, gotSem.Tier)
	}
	if gotSup.Status != protocol.MemoryStatusSuperseded || gotSup.Tier != protocol.MemoryTierHot {
		t.Fatalf("superseded memory must be skipped untouched, got %+v", gotSup)
	}
}

func TestSleepConsolidator_V28ProviderErrorNeverLeaksGeminiSecretToLogs(t *testing.T) {
	ctx := context.Background()
	const secretKey = "AIzaSySECRET_LEAK_TEST_999"
	geminiURL := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse&key=" + secretKey

	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Err: &url.Error{
			Op:  "Post",
			URL: geminiURL,
			Err: errors.New("dial tcp 127.0.0.1:443: connection refused"),
		},
	})
	st, _, sc, _, u, _ := setupSleepTestEnv(t, fp)
	var logBuf bytes.Buffer
	sc.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)

	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "m-sec-1", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户平时喜欢用 Go 写服务端", Embedding: []float32{1, 0, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID: "m-sec-2", UserID: u.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive,
		Content: "用户主力后端语言是 Golang", Embedding: []float32{0.85, 0.526, 0, 0, 0, 0, 0, 0}, TokenEstimate: 10, Version: 1,
	})

	if _, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now); err != nil {
		t.Fatalf("RunForUser: %v", err)
	}
	logs := logBuf.String()
	if strings.Contains(logs, secretKey) || strings.Contains(logs, "key=") {
		t.Fatalf("sleep L3 logs leaked Gemini API key: %s", logs)
	}
	if !strings.Contains(logs, "error_kind=provider_error") {
		t.Fatalf("expected sanitized error_kind=provider_error in sleep logs, got: %s", logs)
	}
}
