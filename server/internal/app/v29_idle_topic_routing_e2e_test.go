package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	v29MainProviderModelID    = "claude-sonnet-4-v29"
	v29AuxProviderModelID     = "gemini-flash-aux-v29"
	v29CompactProviderModelID = "gemini-flash-compact-v29"
)

// v29FakeClock provides a concurrency-safe controllable clock wired into ChatSvc, Assembler, IdleTopicRouter, Worker, and SchedulerSvc.
type v29FakeClock struct {
	mu  sync.RWMutex
	now time.Time
}

func newV29FakeClock(t time.Time) *v29FakeClock {
	return &v29FakeClock{now: t.UTC()}
}

func (c *v29FakeClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *v29FakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t.UTC()
	c.mu.Unlock()
}

func (c *v29FakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	c.now = c.now.Add(d)
	res := c.now
	c.mu.Unlock()
	return res
}

// v29LogCapture captures all slog records emitted via opts.Logger and/or slog.Default().
type v29LogRecord struct {
	Level   slog.Level
	Message string
	Raw     string
}

type v29LogCapture struct {
	mu      sync.Mutex
	records []v29LogRecord
}

func (h *v29LogCapture) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *v29LogCapture) Handle(_ context.Context, r slog.Record) error {
	var sb strings.Builder
	sb.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		sb.WriteByte(' ')
		sb.WriteString(a.Key)
		sb.WriteByte('=')
		sb.WriteString(a.Value.String())
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, v29LogRecord{
		Level:   r.Level,
		Message: r.Message,
		Raw:     sb.String(),
	})
	h.mu.Unlock()
	return nil
}

func (h *v29LogCapture) WithAttrs(attrs []slog.Attr) slog.Handler { return h }
func (h *v29LogCapture) WithGroup(_ string) slog.Handler          { return h }

func (h *v29LogCapture) Snapshot() []v29LogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]v29LogRecord, len(h.records))
	copy(out, h.records)
	return out
}

func (h *v29LogCapture) ContainsSubstring(sub string) bool {
	for _, r := range h.Snapshot() {
		if strings.Contains(r.Raw, sub) {
			return true
		}
	}
	return false
}

type v29E2EEnv struct {
	*testEnv
	fp           *llm.FakeProvider
	emb          *llm.FakeEmbedder
	clock        *v29FakeClock
	logs         *v29LogCapture
	ownerToken   string
	ownerID      string
	bot          protocol.BotDTO
	mainModel    store.Model
	auxModel     store.Model
	compactModel store.Model
}

type v29EnvOptions struct {
	StartTime           time.Time
	ConfigureAuxModel   bool
	ConfigureCompactMod bool
	CaptureDefaultSlog  bool
	Handler             func(ctx context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep
}

func newV29E2EEnv(t *testing.T, opts v29EnvOptions) *v29E2EEnv {
	t.Helper()
	start := opts.StartTime
	if start.IsZero() {
		start = time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	}
	clk := newV29FakeClock(start)

	logCap := &v29LogCapture{}
	logger := slog.New(logCap)
	if opts.CaptureDefaultSlog {
		prev := slog.Default()
		slog.SetDefault(logger)
		t.Cleanup(func() { slog.SetDefault(prev) })
	}

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-super-secret-jwt-key-32-bytes!",
		AccessTokenTTL:         24 * time.Hour,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "FairyOwner",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()

	fp := llm.NewFakeProvider()
	if opts.Handler != nil {
		fp.Handler = opts.Handler
	} else {
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if req.Model.ProviderModelID == v29AuxProviderModelID {
				return llm.FakeStreamStep{
					Chunks: []string{`{"related":false,"reason":"different topic"}`},
					Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 12},
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"收到，已记录当前讨论要点。"},
				Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 24},
			}
		}
	}
	emb := llm.NewFakeEmbedder(16)

	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(emb)

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter: router,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	// Wire shared controllable clock into all V2.9 time-sensitive components.
	application.ChatSvc.SetNowFunc(clk.Now)
	application.Assembler.SetNowFunc(clk.Now)
	application.Worker.SetNowFunc(clk.Now)
	application.SchedulerSvc.SetNowFunc(clk.Now)

	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})

	env := &testEnv{
		app:    application,
		store:  memStore,
		bus:    memBus,
		cache:  memCache,
		server: ts,
	}
	ownerAuth := env.loginOwner(t)

	ctx := context.Background()
	mainModel, err := memStore.CreateModel(ctx, store.Model{
		ID:                    "v29-main-model",
		Provider:              protocol.ProviderAnthropic,
		ProviderModelID:       v29MainProviderModelID,
		DisplayName:           "Claude Sonnet 4 (V2.9)",
		SupportsTools:         true,
		SupportsCaching:       true,
		SupportsVision:        true,
		ContextWindow:         200000,
		MaxOutputTokens:       4096,
		PriceInputMicros:      3_000_000,
		PriceCacheWriteMicros: 3_750_000,
		PriceCacheReadMicros:  300_000,
		PriceOutputMicros:     15_000_000,
		IsDefault:             true,
		IsEnabled:             true,
	})
	if err != nil {
		t.Fatalf("CreateModel main: %v", err)
	}
	rawMain, _ := json.Marshal(mainModel.ID)
	_, _ = memStore.SetSetting(ctx, "default_chat_model_id", rawMain)

	auxModel, err := memStore.CreateModel(ctx, store.Model{
		ID:                    "v29-aux-model",
		Provider:              protocol.ProviderOpenAICompat,
		ProviderModelID:       v29AuxProviderModelID,
		DisplayName:           "Gemini Flash Aux (V2.9)",
		SupportsTools:         false,
		SupportsCaching:       false,
		ContextWindow:         128000,
		MaxOutputTokens:       2048,
		PriceInputMicros:      100_000,
		PriceCacheWriteMicros: 100_000,
		PriceCacheReadMicros:  25_000,
		PriceOutputMicros:     400_000,
		IsDefault:             false,
		IsEnabled:             false, // single-active-main-model design
	})
	if err != nil {
		t.Fatalf("CreateModel aux: %v", err)
	}

	compactModel, err := memStore.CreateModel(ctx, store.Model{
		ID:                    "v29-compact-model",
		Provider:              protocol.ProviderOpenAICompat,
		ProviderModelID:       v29CompactProviderModelID,
		DisplayName:           "Gemini Flash Compact (V2.9)",
		SupportsTools:         false,
		SupportsCaching:       false,
		ContextWindow:         128000,
		MaxOutputTokens:       2048,
		PriceInputMicros:      100_000,
		PriceCacheWriteMicros: 100_000,
		PriceCacheReadMicros:  25_000,
		PriceOutputMicros:     400_000,
		IsDefault:             false,
		IsEnabled:             false,
	})
	if err != nil {
		t.Fatalf("CreateModel compact: %v", err)
	}

	if opts.ConfigureAuxModel {
		rawAux, _ := json.Marshal(auxModel.ID)
		_, _ = memStore.SetSetting(ctx, "extract_model_id", rawAux)
	}
	if opts.ConfigureCompactMod {
		rawComp, _ := json.Marshal(compactModel.ID)
		_, _ = memStore.SetSetting(ctx, "context_compact_model_id", rawComp)
	}

	resp, raw := env.doJSON(t, http.MethodGet, "/v1/bots", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	if len(bots) == 0 {
		t.Fatalf("expected at least 1 default bot")
	}

	return &v29E2EEnv{
		testEnv:      env,
		fp:           fp,
		emb:          emb,
		clock:        clk,
		logs:         logCap,
		ownerToken:   ownerAuth.AccessToken,
		ownerID:      ownerAuth.User.ID,
		bot:          bots[0],
		mainModel:    mainModel,
		auxModel:     auxModel,
		compactModel: compactModel,
	}
}

func (e *v29E2EEnv) sendChatTurn(t *testing.T, token, botID, content string) protocol.SendMessageResponse {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/v1/bots/"+botID+"/messages", token, protocol.SendMessageRequest{
		Content: content,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("sendChatTurn status=%d body=%s", resp.StatusCode, string(raw))
	}
	sr := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, e.server.URL, token, sr.RunID)
	return sr
}

func (e *v29E2EEnv) createExtraBot(t *testing.T, token, name string) protocol.BotDTO {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/v1/bots", token, protocol.CreateBotRequest{
		Name: name,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("createExtraBot %s status=%d body=%s", name, resp.StatusCode, string(raw))
	}
	return decodeEnvelope[protocol.BotDTO](t, raw).Data
}

func (e *v29E2EEnv) registerAndApproveUser(t *testing.T, email, password, nickname string) (protocol.AuthTokenResponse, protocol.BotDTO) {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    email,
		Password: password,
		Nickname: nickname,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("register %s status=%d body=%s", email, resp.StatusCode, string(raw))
	}
	regResp := decodeEnvelope[protocol.RegisterResponse](t, raw).Data
	resp2, raw2 := e.doJSON(t, http.MethodPost, "/v1/admin/users/"+regResp.User.ID+"/approve", e.ownerToken, nil)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("approve %s status=%d body=%s", email, resp2.StatusCode, string(raw2))
	}
	resp3, raw3 := e.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    email,
		Password: password,
		DeviceID: "v29-device-" + nickname,
		Platform: protocol.PlatformMacOS,
	})
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("login %s status=%d body=%s", email, resp3.StatusCode, string(raw3))
	}
	authResp := decodeEnvelope[protocol.AuthTokenResponse](t, raw3).Data
	resp4, raw4 := e.doJSON(t, http.MethodGet, "/v1/bots", authResp.AccessToken, nil)
	if resp4.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bots %s status=%d body=%s", email, resp4.StatusCode, string(raw4))
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw4).Data.Bots
	if len(bots) == 0 {
		t.Fatalf("expected default bot for %s", email)
	}
	return authResp, bots[0]
}

func (e *v29E2EEnv) mustOpenSegment(t *testing.T, userID, botID string) store.TopicSegment {
	t.Helper()
	seg, err := e.store.GetOpenTopicSegment(context.Background(), userID, botID)
	if err != nil || seg == nil {
		t.Fatalf("GetOpenTopicSegment(%s,%s): seg=%v err=%v", userID, botID, seg, err)
	}
	return *seg
}

func (e *v29E2EEnv) drainWorkerJobs(t *testing.T, now time.Time, maxSteps int) int {
	t.Helper()
	ctx := context.Background()
	count := 0
	for i := 0; i < maxSteps; i++ {
		processed, err := e.app.Worker.ProcessOne(ctx, now)
		if err != nil {
			t.Fatalf("Worker.ProcessOne step %d: %v", i, err)
		}
		if !processed {
			break
		}
		count++
	}
	return count
}

func (e *v29E2EEnv) drainWorkerJobsAllowError(now time.Time, maxSteps int) (int, int) {
	ctx := context.Background()
	processedCount := 0
	errCount := 0
	for i := 0; i < maxSteps; i++ {
		processed, err := e.app.Worker.ProcessOne(ctx, now)
		if err != nil {
			errCount++
		}
		if !processed {
			break
		}
		processedCount++
	}
	return processedCount, errCount
}

func (e *v29E2EEnv) pendingJobsByKind(t *testing.T, kind store.BGJobKind) []store.BGJob {
	t.Helper()
	jobs, err := e.store.ListJobs(context.Background(), store.JobStatusPending)
	if err != nil {
		t.Fatalf("ListJobs(pending): %v", err)
	}
	var out []store.BGJob
	for _, j := range jobs {
		if j.Kind == kind {
			out = append(out, j)
		}
	}
	return out
}

func isV29DecisionReq(req llm.StreamRequest) bool {
	return strings.Contains(req.SystemPrefix, "fast topic-continuity classifier")
}

func isV29PreheatReq(req llm.StreamRequest) bool {
	return strings.Contains(req.SystemPrefix, "lightweight background conversation summarizer")
}

func isV29CompactReq(req llm.StreamRequest) bool {
	return strings.Contains(req.SystemPrefix, "Summarize this closed conversation segment")
}

func extractPrevTopicSummaryBlock(text string) string {
	const openTag = "<prev_topic_summary>"
	const closeTag = "</prev_topic_summary>"
	start := strings.Index(text, openTag)
	if start < 0 {
		return ""
	}
	end := strings.Index(text[start:], closeTag)
	if end < 0 {
		return ""
	}
	return text[start+len(openTag) : start+end]
}

// =============================================================================
// 1. TestV29_E2E_IdleGateAndShortCircuitProtections
// =============================================================================
func TestV29_E2E_IdleGateAndShortCircuitProtections(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		auxCalls int
		mainReqs []llm.StreamRequest
	)
	env := newV29E2EEnv(t, v29EnvOptions{
		StartTime:         time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC),
		ConfigureAuxModel: true,
		Handler: func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			mu.Lock()
			if req.Model.ProviderModelID == v29AuxProviderModelID {
				if isV29DecisionReq(req) {
					auxCalls++
					mu.Unlock()
					return llm.FakeStreamStep{
						Chunks: []string{`{"related":false,"reason":"new topic"}`},
						Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 10},
					}
				}
				mu.Unlock()
				// Other auxiliary tasks (e.g. V2.8 QueryRewriter / memory_extract) sharing extract_model_id.
				return llm.FakeStreamStep{
					Chunks: []string{`{"queries":[],"memories":[]}`},
					Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 6},
				}
			}
			mainReqs = append(mainReqs, req)
			mu.Unlock()
			return llm.FakeStreamStep{
				Chunks: []string{"好的，已处理你的问题。"},
				Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		},
	})

	getAuxCalls := func() int {
		mu.Lock()
		defer mu.Unlock()
		return auxCalls
	}

	// --- L0 Check 1: <30m (29m59s) MUST NOT invoke decision model or switch ---
	for i := 1; i <= 5; i++ {
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("第%d轮：我们在讨论 PostgreSQL WAL 压缩与主从延迟优化细节。", i))
		env.clock.Advance(time.Minute)
	}
	seg1 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if seg1.LastUserInteractionAt == nil {
		t.Fatalf("expected LastUserInteractionAt to be stamped after interactive turns")
	}
	env.clock.Set(seg1.LastUserInteractionAt.Add(29*time.Minute + 59*time.Second))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "完全换一个毫不相干的话题：我想买一台便携咖啡机去露营。")
	segAfter29m59s := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if segAfter29m59s.ID != seg1.ID {
		t.Fatalf("L0 <30m (29m59s) MUST stay in segment %s, got %s", seg1.ID, segAfter29m59s.ID)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L0 <30m MUST make 0 aux calls, got %d", getAuxCalls())
	}

	// --- L0 Check 2: <4 turns && <2000 tokens MUST NOT invoke decision model or switch ---
	botSmall := env.createExtraBot(t, env.ownerToken, "SmallVolumeBot")
	env.sendChatTurn(t, env.ownerToken, botSmall.ID, "你好，聊两句天气。")
	env.clock.Advance(time.Minute)
	env.sendChatTurn(t, env.ownerToken, botSmall.ID, "今天晴天不错。")
	segSmall := env.mustOpenSegment(t, env.ownerID, botSmall.ID)
	env.clock.Set(segSmall.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, botSmall.ID, "帮我写一份完全不同的 Go 并发调度器设计方案。")
	segSmallAfter := env.mustOpenSegment(t, env.ownerID, botSmall.ID)
	if segSmallAfter.ID != segSmall.ID {
		t.Fatalf("L0 <4 turns && <2000 tokens MUST stay in segment %s, got %s", segSmall.ID, segSmallAfter.ID)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L0 low-volume MUST make 0 aux calls, got %d", getAuxCalls())
	}

	// --- L1 P1-P4 Short-Circuits inside 30m-24h window (ALL 0ms KEEP, 0 L2 decision calls!) ---
	// P1: Pending tool approval on bot -> workflow protection MUST keep segment, 0 L2 calls!
	segCurr := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	msgsCurr, err := env.store.ListMessagesBySeqRange(ctx, env.ownerID, env.bot.ID, segCurr.StartSeq, segCurr.EndSeq+10)
	if err != nil || len(msgsCurr) == 0 {
		t.Fatalf("ListMessagesBySeqRange: %v", err)
	}
	var lastAssistant store.Message
	for i := len(msgsCurr) - 1; i >= 0; i-- {
		if msgsCurr[i].Role == protocol.MessageRoleAssistant {
			lastAssistant = msgsCurr[i]
			break
		}
	}
	p1Time := segCurr.LastUserInteractionAt.Add(45 * time.Minute)
	env.clock.Set(p1Time)
	approvalRec, err := env.store.CreateToolApproval(ctx, store.ToolApproval{
		ID:          uuid.NewString(),
		OperationID: "op-v29-p1-" + uuid.NewString(),
		UserID:      env.ownerID,
		BotID:       env.bot.ID,
		MessageID:   lastAssistant.ID,
		Source:      protocol.ToolApprovalSourceChat,
		SourceKey:   "demo:write",
		ToolCallID:  "tc-p1",
		ToolName:    "demo_write_note",
		HumanTitle:  "保存方案备忘",
		RiskLevel:   protocol.ToolApprovalRiskWrite,
		Status:      protocol.ToolApprovalPending,
		ExpiresAt:   p1Time.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval P1: %v", err)
	}
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "今天晚饭我想自己在家烤牛排配红酒，你有什么火候建议吗？")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segCurr.ID {
		t.Fatalf("L1 P1 pending approval MUST keep segment %s, got %s", segCurr.ID, got)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L1 P1 MUST make 0 L2 calls, got %d", getAuxCalls())
	}
	// Resolve pending approval so subsequent checks test P2, P3, P4 cleanly.
	_, _, _ = env.store.CancelToolApproval(ctx, env.ownerID, approvalRec.ID, nil, p1Time)

	// P2: Explicit quote reply targeting an active-segment message -> 0ms KEEP, 0 L2 calls!
	segCurr = env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segCurr.LastUserInteractionAt.Add(45 * time.Minute))
	quoteID := lastAssistant.ID
	respQ, rawQ := env.doJSON(t, http.MethodPost, "/v1/bots/"+env.bot.ID+"/messages", env.ownerToken, protocol.SendMessageRequest{
		Content:          "帮我看下这段结论在另一套业务里能不能直接复用？",
		ReplyToMessageID: &quoteID,
	})
	if respQ.StatusCode != http.StatusCreated && respQ.StatusCode != http.StatusOK {
		t.Fatalf("P2 quote send status=%d body=%s", respQ.StatusCode, string(rawQ))
	}
	srQ := decodeEnvelope[protocol.SendMessageResponse](t, rawQ).Data
	_ = readRunSSEEvents(t, env.server.URL, env.ownerToken, srQ.RunID)
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segCurr.ID {
		t.Fatalf("L1 P2 quote reply MUST keep segment %s, got %s", segCurr.ID, got)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L1 P2 MUST make 0 L2 calls, got %d", getAuxCalls())
	}

	// P3: Pure attachment supplement (pending attachment + brief note "见附件") -> 0ms KEEP, 0 L2 calls!
	segCurr = env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segCurr.LastUserInteractionAt.Add(45 * time.Minute))
	attP3, err := env.store.CreateAttachment(ctx, store.Attachment{
		ID:                 uuid.NewString(),
		UserID:             env.ownerID,
		BotID:              env.bot.ID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "wal_metrics.txt",
		MIMEType:           "text/plain",
		SizeBytes:          128,
		StorageKey:         "test/wal_metrics.txt",
		SHA256:             strings.Repeat("b", 64),
		Status:             protocol.AttachmentStatusPending,
		SummaryPlaceholder: "[文件: wal_metrics.txt]",
		ExtractedText:      "wal_compression=lz4",
	})
	if err != nil {
		t.Fatalf("CreateAttachment P3: %v", err)
	}
	respAtt, rawAtt := env.doJSON(t, http.MethodPost, "/v1/bots/"+env.bot.ID+"/messages", env.ownerToken, protocol.SendMessageRequest{
		Content:       "见附件",
		AttachmentIDs: []string{attP3.ID},
	})
	if respAtt.StatusCode != http.StatusCreated && respAtt.StatusCode != http.StatusOK {
		t.Fatalf("P3 attachment send status=%d body=%s", respAtt.StatusCode, string(rawAtt))
	}
	srAtt := decodeEnvelope[protocol.SendMessageResponse](t, rawAtt).Data
	_ = readRunSSEEvents(t, env.server.URL, env.ownerToken, srAtt.RunID)
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segCurr.ID {
		t.Fatalf("L1 P3 attachment supplement MUST keep segment %s, got %s", segCurr.ID, got)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L1 P3 MUST make 0 L2 calls, got %d", getAuxCalls())
	}

	// P4: Clear referential / continuation cue & short follow-up -> 0ms KEEP, 0 L2 calls!
	segCurr = env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segCurr.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "继续刚才那个 PostgreSQL WAL 压缩方案，顺便看下 checkpoint。")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segCurr.ID {
		t.Fatalf("L1 P4 back-reference MUST keep segment %s, got %s", segCurr.ID, got)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L1 P4 back-reference MUST make 0 L2 calls, got %d", getAuxCalls())
	}
	segCurr = env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segCurr.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "然后呢？")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segCurr.ID {
		t.Fatalf("L1 P4 short follow-up MUST keep segment %s, got %s", segCurr.ID, got)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L1 P4 short follow-up MUST make 0 L2 calls, got %d", getAuxCalls())
	}

	// --- Remove extract_model_id: verify 30m-24h conservative KEEP & >=24h P5 SWITCH with 0 aux calls ---
	rawEmpty, _ := json.Marshal("")
	_, _ = env.store.SetSetting(ctx, "extract_model_id", rawEmpty)

	segNoAux := env.mustOpenSegment(t, env.ownerID, env.bot.ID)

	// 30m-24h without extract_model_id -> 0ms KEEP, 0 aux calls, NEVER calls main model for decision!
	env.clock.Set(segNoAux.LastUserInteractionAt.Add(50 * time.Minute))
	mu.Lock()
	mainBefore := len(mainReqs)
	mu.Unlock()
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "请帮我重构一个完全无关的 Rust 异步 HTTP 服务器连接池模块。")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segNoAux.ID {
		t.Fatalf("30m-24h without extract_model_id MUST conservatively keep %s, got %s", segNoAux.ID, got)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("without extract_model_id MUST make 0 aux calls, got %d", getAuxCalls())
	}
	mu.Lock()
	mainDelta := len(mainReqs) - mainBefore
	mu.Unlock()
	if mainDelta != 1 {
		t.Fatalf("without extract_model_id MUST invoke main model ONLY once (for actual reply), got %d calls", mainDelta)
	}

	// P5: >=24h without extract_model_id -> 0ms SWITCH, 0 aux calls, main model receives <prev_topic_summary>!
	segBeforeP5 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segBeforeP5.LastUserInteractionAt.Add(25 * time.Hour))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "早安，今天帮我审一份新的季度 OKR 草案。")
	segAfterP5 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if segAfterP5.ID == segBeforeP5.ID {
		t.Fatalf("L1 P5 >=24h without extract_model_id MUST switch away from %s", segBeforeP5.ID)
	}
	if getAuxCalls() != 0 {
		t.Fatalf("L1 P5 MUST make 0 aux calls, got %d", getAuxCalls())
	}
	mu.Lock()
	lastMain := mainReqs[len(mainReqs)-1]
	mu.Unlock()
	if len(lastMain.Messages) == 0 || !strings.Contains(lastMain.Messages[len(lastMain.Messages)-1].CombinedText(), "<prev_topic_summary>") {
		t.Fatalf("L1 P5 switch MUST inject <prev_topic_summary> on Epoch Turn 1")
	}
}

// =============================================================================
// 2. TestV29_E2E_DecisionModelSwitchTimeoutCircuitBreakerAndAdminReset
// =============================================================================
func TestV29_E2E_DecisionModelSwitchTimeoutCircuitBreakerAndAdminReset(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		auxMode  = "switch" // "switch" | "timeout" | "bad_json" | "error"
		auxReqs  []llm.StreamRequest
		mainReqs []llm.StreamRequest
	)
	env := newV29E2EEnv(t, v29EnvOptions{
		StartTime:         time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC),
		ConfigureAuxModel: true,
		Handler: func(reqCtx context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if req.Model.ProviderModelID == v29AuxProviderModelID {
				if !isV29DecisionReq(req) {
					return llm.FakeStreamStep{
						Chunks: []string{`{"queries":[],"memories":[]}`},
						Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 6},
					}
				}
				mu.Lock()
				auxReqs = append(auxReqs, req)
				mode := auxMode
				mu.Unlock()
				switch mode {
				case "switch":
					return llm.FakeStreamStep{
						Chunks: []string{`{"related":false,"reason":"distinct domain"}`},
						Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 15},
					}
				case "timeout":
					// Wait for IdleTopicRouter's real 1000ms decision timeout context to expire.
					select {
					case <-reqCtx.Done():
						return llm.FakeStreamStep{Err: reqCtx.Err()}
					case <-time.After(3 * time.Second):
						return llm.FakeStreamStep{Chunks: []string{`{"related":false}`}}
					}
				case "bad_json":
					return llm.FakeStreamStep{
						Chunks: []string{`{invalid_json_response`},
						Usage:  llm.TokenUsage{InputTokens: 70, OutputTokens: 10},
					}
				case "error":
					return llm.FakeStreamStep{Err: errors.New("upstream 503 overloaded")}
				}
			}
			mu.Lock()
			mainReqs = append(mainReqs, req)
			mu.Unlock()
			return llm.FakeStreamStep{
				Chunks: []string{"好的，已处理。"},
				Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 20},
			}
		},
	})

	// Seed 5 interactive turns on Bot 1, including an attachment with SummaryPlaceholder + secret ExtractedText.
	for i := 1; i <= 5; i++ {
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("星火项目微服务拆分第%d轮：围绕网关鉴权和 PR-9012 展开。", i))
		env.clock.Advance(time.Minute)
	}
	seg1 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	msgs1, _ := env.store.ListMessagesBySeqRange(ctx, env.ownerID, env.bot.ID, seg1.StartSeq, seg1.EndSeq)
	var latestUserMsg store.Message
	for i := len(msgs1) - 1; i >= 0; i-- {
		if msgs1[i].Role == protocol.MessageRoleUser {
			latestUserMsg = msgs1[i]
			break
		}
	}
	// Persist an attachment linked to the latest user message with raw ExtractedText that MUST NEVER enter L2 prompt.
	_, err := env.store.CreateAttachment(ctx, store.Attachment{
		ID:                 uuid.NewString(),
		UserID:             env.ownerID,
		BotID:              env.bot.ID,
		MessageID:          &latestUserMsg.ID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "arch_v29.pdf",
		MIMEType:           "application/pdf",
		SizeBytes:          2048,
		StorageKey:         "test/arch_v29.pdf",
		SHA256:             strings.Repeat("a", 64),
		Status:             protocol.AttachmentStatusAttached,
		SummaryPlaceholder: "[文件: arch_v29.pdf]",
		ExtractedText:      "SECRET_RAW_ATTACHMENT_BODY_DO_NOT_LEAK_999",
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	// --- Part A: L2 Decision Model Switch, Params, PM-720 Strip, Attachment Hygiene, Carryover <=300 tokens ---
	env.clock.Set(seg1.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "请帮我起草一份夏季员工团建海岛游预算表和物资清单。")

	seg2 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if seg2.ID == seg1.ID {
		t.Fatalf("expected L2 decision model to switch from %s to new segment", seg1.ID)
	}
	mu.Lock()
	if len(auxReqs) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 L2 aux request, got %d", len(auxReqs))
	}
	l2Req := auxReqs[0]
	lastMain := mainReqs[len(mainReqs)-1]
	mu.Unlock()

	if !l2Req.DisableThinking {
		t.Fatalf("L2 decision call MUST set DisableThinking=true")
	}
	if l2Req.Temperature == nil || *l2Req.Temperature != 0 {
		t.Fatalf("L2 decision call MUST set Temperature=0, got %v", l2Req.Temperature)
	}
	l2Body := l2Req.Messages[0].CombinedText()
	if strings.Contains(l2Body, "SECRET_RAW_ATTACHMENT_BODY_DO_NOT_LEAK_999") {
		t.Fatalf("SECURITY VIOLATION: raw attachment ExtractedText leaked into L2 prompt")
	}
	if !strings.Contains(l2Body, "[文件: arch_v29.pdf]") {
		t.Fatalf("expected attachment SummaryPlaceholder in L2 prompt, got:\n%s", l2Body)
	}
	if strings.Contains(l2Body, "<current_time>") || strings.Contains(l2Body, "<system_clock>") {
		t.Fatalf("PM-720 dynamic headers MUST be stripped from L2 prompt, got:\n%s", l2Body)
	}

	turn1Text := lastMain.Messages[len(lastMain.Messages)-1].CombinedText()
	carryBlock := extractPrevTopicSummaryBlock(turn1Text)
	if strings.TrimSpace(carryBlock) == "" {
		t.Fatalf("expected <prev_topic_summary> on Epoch Turn 1 after L2 switch")
	}
	if tok := store.EstimateTokens(carryBlock); tok > 300 {
		t.Fatalf("expected <prev_topic_summary> <= 300 tokens, got %d", tok)
	}

	// --- Part B: Timeout (>1000ms), Invalid JSON, and Provider Error -> 3 consecutive failures open CB ---
	// Build 5 turns on Bot 1 (in seg2) and also prepare Bot 2 & Bot 3 with 5 turns so we can test
	// 4th-call 0ms skip AND immediate Admin reset while still well inside the 30-minute CB cooldown!
	for i := 1; i <= 4; i++ {
		env.clock.Advance(time.Minute)
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("团建海岛游第%d轮：预算拆解与安全预案。", i))
	}
	bot2 := env.createExtraBot(t, env.ownerToken, "CBProbeBot2")
	bot3 := env.createExtraBot(t, env.ownerToken, "CBProbeBot3")
	for _, b := range []protocol.BotDTO{bot2, bot3} {
		for i := 1; i <= 5; i++ {
			env.clock.Advance(time.Minute)
			env.sendChatTurn(t, env.ownerToken, b.ID, fmt.Sprintf("%s 第%d轮：财务季度报表对账逻辑。", b.Name, i))
		}
	}

	// Failure 1: Timeout > 1000ms -> conservative KEEP
	mu.Lock()
	auxMode = "timeout"
	mu.Unlock()
	segB := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segB.LastUserInteractionAt.Add(40 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "完全无关的新主题：讨论量子纠错码的表面码阈值。")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segB.ID {
		t.Fatalf("L2 timeout MUST conservatively keep segment %s, got %s", segB.ID, got)
	}

	// Failure 2: Invalid JSON -> conservative KEEP
	mu.Lock()
	auxMode = "bad_json"
	mu.Unlock()
	segB = env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segB.LastUserInteractionAt.Add(40 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "另一个新主题：如何调校机械键盘卫星轴润滑。")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segB.ID {
		t.Fatalf("L2 invalid JSON MUST conservatively keep segment %s, got %s", segB.ID, got)
	}

	// Failure 3: Provider error -> conservative KEEP AND opens circuit breaker (30m TTL)
	mu.Lock()
	auxMode = "error"
	mu.Unlock()
	segB = env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	env.clock.Set(segB.LastUserInteractionAt.Add(40 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "再来一个新主题：地中海橄榄油冷榨工艺区别。")
	if got := env.mustOpenSegment(t, env.ownerID, env.bot.ID).ID; got != segB.ID {
		t.Fatalf("L2 provider error MUST conservatively keep segment %s, got %s", segB.ID, got)
	}

	// Verify circuit breaker key exists in StateCache!
	cbKey := chatctx.IdleTopicRouterCircuitKey(env.auxModel.ID)
	if _, ok, err := env.cache.GetKV(ctx, cbKey); err != nil || !ok {
		t.Fatalf("expected circuit breaker key %q to be OPEN in StateCache, ok=%v err=%v", cbKey, ok, err)
	}

	// 4th call (on Bot 2, whose LastUserInteractionAt is >40m ago while CB is only 1m old):
	// MUST 0ms-skip without invoking aux model!
	mu.Lock()
	auxMode = "switch"
	auxCountBefore4th := len(auxReqs)
	mu.Unlock()
	env.clock.Advance(time.Minute) // only 1m into 30m cooldown!
	segBot2Before := env.mustOpenSegment(t, env.ownerID, bot2.ID)
	env.sendChatTurn(t, env.ownerToken, bot2.ID, "换一个完全不同的领域：帮我规划南美巴塔哥尼亚徒步装备。")
	if got := env.mustOpenSegment(t, env.ownerID, bot2.ID).ID; got != segBot2Before.ID {
		t.Fatalf("4th call while circuit breaker is OPEN MUST skip and keep segment %s, got %s", segBot2Before.ID, got)
	}
	mu.Lock()
	auxCountAfter4th := len(auxReqs)
	mu.Unlock()
	if auxCountAfter4th != auxCountBefore4th {
		t.Fatalf("4th call under OPEN circuit MUST make 0 aux LLM calls (before=%d after=%d)", auxCountBefore4th, auxCountAfter4th)
	}

	// --- Part C: Real HTTP Admin PATCH /v1/admin/models/{id} (connection/config update) immediately clears CB before 30m expires ---
	newBaseURL := "https://api.v29-refreshed.example/v1"
	respPatch, rawPatch := env.doJSON(t, http.MethodPatch, "/v1/admin/models/"+env.auxModel.ID, env.ownerToken, protocol.UpdateModelRequest{
		BaseURL: &newBaseURL,
	})
	if respPatch.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /v1/admin/models/%s status=%d body=%s", env.auxModel.ID, respPatch.StatusCode, string(rawPatch))
	}
	if _, ok, _ := env.cache.GetKV(ctx, cbKey); ok {
		t.Fatalf("admin model update MUST immediately delete circuit breaker key %q", cbKey)
	}

	// Only 2m after CB was opened (28m left on original 30m cooldown!), Bot 3 sends a new topic -> MUST invoke aux & switch!
	env.clock.Advance(time.Minute)
	segBot3Before := env.mustOpenSegment(t, env.ownerID, bot3.ID)
	env.sendChatTurn(t, env.ownerToken, bot3.ID, "完全无关的话题：请介绍古罗马混凝土的火山灰配方原理。")
	segBot3After := env.mustOpenSegment(t, env.ownerID, bot3.ID)
	if segBot3After.ID == segBot3Before.ID {
		t.Fatalf("after admin model reset cleared CB, Bot 3 MUST immediately invoke L2 and switch away from %s", segBot3Before.ID)
	}
	mu.Lock()
	auxCountAfterReset := len(auxReqs)
	mu.Unlock()
	if auxCountAfterReset != auxCountAfter4th+1 {
		t.Fatalf("expected exactly +1 aux call after admin CB reset, got before=%d after=%d", auxCountAfter4th, auxCountAfterReset)
	}
}

// =============================================================================
// 3. TestV29_E2E_PreheatDebounceCompactReuseAndZeroLatencyCarryover
// =============================================================================
func TestV29_E2E_PreheatDebounceCompactReuseAndZeroLatencyCarryover(t *testing.T) {
	ctx := context.Background()
	const preheatSummaryLLM = "正在推进星火项目网关限流改造，已完成基础方案评审，待补充压测数据。"
	var (
		mu              sync.Mutex
		auxCalls        int
		preheatCalls    int
		compactLLMCalls int
		mainReqs        []llm.StreamRequest
	)
	env := newV29E2EEnv(t, v29EnvOptions{
		StartTime:           time.Date(2026, 6, 17, 14, 0, 0, 0, time.UTC),
		ConfigureAuxModel:   true,
		ConfigureCompactMod: true,
		Handler: func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			mu.Lock()
			defer mu.Unlock()
			switch req.Model.ProviderModelID {
			case v29AuxProviderModelID, v29CompactProviderModelID:
				if isV29PreheatReq(req) {
					preheatCalls++
					return llm.FakeStreamStep{
						Chunks: []string{preheatSummaryLLM},
						Usage:  llm.TokenUsage{InputTokens: 140, OutputTokens: 32},
					}
				}
				if isV29CompactReq(req) {
					compactLLMCalls++
					return llm.FakeStreamStep{
						Chunks: []string{`{"summary":"SHOULD_NOT_CALL_COMPACT_LLM","key_entities":[]}`},
						Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
					}
				}
				if isV29DecisionReq(req) {
					auxCalls++
					return llm.FakeStreamStep{
						Chunks: []string{`{"related":false,"reason":"different topic"}`},
						Usage:  llm.TokenUsage{InputTokens: 70, OutputTokens: 12},
					}
				}
				// Background memory_extract or query_rewrite: return valid empty JSON.
				return llm.FakeStreamStep{
					Chunks: []string{`{"queries":[],"memories":[]}`},
					Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 6},
				}
			default:
				mainReqs = append(mainReqs, req)
				return llm.FakeStreamStep{
					Chunks: []string{"好的，已记录。"},
					Usage:  llm.TokenUsage{InputTokens: 110, OutputTokens: 22},
				}
			}
		},
	})

	// Send 5 consecutive turns 1m apart; verify topic_preheat dedupe + run_after debounce after every turn!
	var prevRunAfter time.Time
	for i := 1; i <= 5; i++ {
		turnNow := env.clock.Advance(time.Minute)
		msg := fmt.Sprintf("星火项目第%d轮：我们在修改 server/internal/context/idle_router.go 并跟踪 PR-2901 的限流阈值。", i)
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, msg)

		preJobs := env.pendingJobsByKind(t, store.JobKindTopicPreheat)
		if len(preJobs) != 1 {
			t.Fatalf("turn %d: expected exactly 1 deduped pending topic_preheat job, got %d", i, len(preJobs))
		}
		if !prevRunAfter.IsZero() && !preJobs[0].RunAfter.After(prevRunAfter) {
			t.Fatalf("turn %d: expected topic_preheat run_after to debounce forward (prev=%v curr=%v)", i, prevRunAfter, preJobs[0].RunAfter)
		}
		if preJobs[0].RunAfter.Before(turnNow.Add(9 * time.Minute)) {
			t.Fatalf("turn %d: expected topic_preheat run_after ~= now+10m, got %v (now=%v)", i, preJobs[0].RunAfter, turnNow)
		}
		prevRunAfter = preJobs[0].RunAfter
	}

	// Attach an active unfinished todo item on the latest assistant message so preheat MUST retain it.
	seg1 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	msgs1, _ := env.store.ListMessagesBySeqRange(ctx, env.ownerID, env.bot.ID, seg1.StartSeq, seg1.EndSeq+10)
	var lastAssist store.Message
	for i := len(msgs1) - 1; i >= 0; i-- {
		if msgs1[i].Role == protocol.MessageRoleAssistant {
			lastAssist = msgs1[i]
			break
		}
	}
	lastAssist.TodoItems = []protocol.TodoItemDTO{
		{ID: "t-v29-1", Title: "补充灰度回滚检查单", Status: protocol.TodoStatusInProgress},
	}
	if _, err := env.store.UpdateMessage(ctx, lastAssist); err != nil {
		t.Fatalf("UpdateMessage todo: %v", err)
	}

	// At +9m (before 10m debounce expires): Worker runs 0 preheat jobs!
	env.drainWorkerJobs(t, env.clock.Now().Add(9*time.Minute), 10)
	mu.Lock()
	if preheatCalls != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 preheat calls before 10m quiet debounce, got %d", preheatCalls)
	}
	mu.Unlock()

	// Advance clock by 11m (>= 10m quiet): Worker executes topic_preheat!
	afterQuiet := env.clock.Advance(11 * time.Minute)
	env.drainWorkerJobs(t, afterQuiet, 10)

	preheatedSeg, err := env.store.GetTopicSegmentByID(ctx, env.ownerID, seg1.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if strings.TrimSpace(preheatedSeg.PreheatedSummary) == "" {
		t.Fatalf("expected non-empty PreheatedSummary after 11m quiet preheat")
	}
	if preheatedSeg.PreheatedThroughSeq != lastAssist.Seq {
		t.Fatalf("expected PreheatedThroughSeq=%d, got %d", lastAssist.Seq, preheatedSeg.PreheatedThroughSeq)
	}
	if tok := store.EstimateTokens(preheatedSeg.PreheatedSummary); tok > 300 {
		t.Fatalf("expected PreheatedSummary <= 300 tokens, got %d", tok)
	}
	if strings.Contains(preheatedSeg.PreheatedSummary, "补充灰度回滚检查单") || strings.Contains(preheatedSeg.PreheatedSummary, "<active_todos>") {
		t.Fatalf("historical TodoItems must not be injected into PreheatedSummary, got:\n%s", preheatedSeg.PreheatedSummary)
	}
	if !strings.Contains(preheatedSeg.PreheatedSummary, "PR-2901") {
		t.Fatalf("expected opaque identifier PR-2901 preserved in PreheatedSummary, got:\n%s", preheatedSeg.PreheatedSummary)
	}

	// Advance clock to 40m idle since last user interaction -> new topic soft switch!
	// MUST use PreheatedSummary in 0ms with 0 sync compression LLM calls!
	env.clock.Set(seg1.LastUserInteractionAt.Add(42 * time.Minute))
	mu.Lock()
	compactCallsBeforeSwitch := compactLLMCalls
	preheatCallsBeforeSwitch := preheatCalls
	mu.Unlock()

	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "换个新方向，帮我整理一份家庭绿植冬季防冻养护指南。")
	seg2 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if seg2.ID == seg1.ID {
		t.Fatalf("expected soft switch away from %s after 42m idle", seg1.ID)
	}
	mu.Lock()
	lastMain := mainReqs[len(mainReqs)-1]
	compactCallsAfterSwitch := compactLLMCalls
	preheatCallsAfterSwitch := preheatCalls
	mu.Unlock()
	if compactCallsAfterSwitch != compactCallsBeforeSwitch || preheatCallsAfterSwitch != preheatCallsBeforeSwitch {
		t.Fatalf("0ms carryover MUST NOT call sync compression/preheat LLM (compact %d->%d, preheat %d->%d)",
			compactCallsBeforeSwitch, compactCallsAfterSwitch, preheatCallsBeforeSwitch, preheatCallsAfterSwitch)
	}
	turn1Body := lastMain.Messages[len(lastMain.Messages)-1].CombinedText()
	if !strings.Contains(turn1Body, preheatedSeg.PreheatedSummary) {
		t.Fatalf("expected Epoch Turn 1 <prev_topic_summary> to reuse exact PreheatedSummary:\nwant: %s\ngot:  %s",
			preheatedSeg.PreheatedSummary, turn1Body)
	}

	// Now drain async topic_compact job -> MUST reuse PreheatedSummary directly with 0 compact LLM calls
	// AND refresh SearchTokens (search_tsv)!
	env.drainWorkerJobs(t, env.clock.Now().Add(time.Second), 10)
	mu.Lock()
	compactCallsAfterCompact := compactLLMCalls
	mu.Unlock()
	if compactCallsAfterCompact != 0 {
		t.Fatalf("topic_compact MUST skip LLM summarization when PreheatedSummary covers segment, got %d compact LLM calls", compactCallsAfterCompact)
	}
	closedOld, err := env.store.GetTopicSegmentByID(ctx, env.ownerID, seg1.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID closedOld: %v", err)
	}
	if closedOld.Status != store.TopicSegmentClosed {
		t.Fatalf("expected closed old segment status, got %s", closedOld.Status)
	}
	if closedOld.Summary != preheatedSeg.PreheatedSummary {
		t.Fatalf("expected topic_compact to reuse exact PreheatedSummary:\nwant: %q\ngot:  %q", preheatedSeg.PreheatedSummary, closedOld.Summary)
	}
	if strings.TrimSpace(closedOld.SearchTokens) == "" {
		t.Fatalf("expected topic_compact to refresh SearchTokens (search_tsv) on reused preheat summary")
	}
}

// =============================================================================
// 4. TestV29_E2E_V27KVCache15TurnInvarianceAndV28CrossSegmentRecall
// =============================================================================
func TestV29_E2E_V27KVCache15TurnInvarianceAndV28CrossSegmentRecall(t *testing.T) {
	ctx := context.Background()
	var (
		mu           sync.Mutex
		mainCaptured []v27CapturedCall
	)
	env := newV29E2EEnv(t, v29EnvOptions{
		StartTime:           time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC),
		ConfigureAuxModel:   true,
		ConfigureCompactMod: true,
		CaptureDefaultSlog:  true,
		Handler: func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			switch req.Model.ProviderModelID {
			case v29AuxProviderModelID:
				if isV29PreheatReq(req) {
					return llm.FakeStreamStep{
						Chunks: []string{"星火项目的 PostgreSQL 分区方案：决定按 created_at 按月做 range partition 并归档至 s3_archive。"},
						Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 35},
					}
				}
				if isV29DecisionReq(req) {
					return llm.FakeStreamStep{
						Chunks: []string{`{"related":false,"reason":"new topic"}`},
						Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 12},
					}
				}
				return llm.FakeStreamStep{
					Chunks: []string{`{"queries":[],"memories":[]}`},
					Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 6},
				}
			case v29CompactProviderModelID:
				return llm.FakeStreamStep{
					Chunks: []string{`{"summary":"星火项目的 PostgreSQL 分区方案：决定按 created_at 按月做 range partition 并归档至 s3_archive。","key_entities":["星火项目","PostgreSQL","s3_archive"]}`},
					Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 35},
				}
			default:
				mu.Lock()
				idx := len(mainCaptured) + 1
				mainCaptured = append(mainCaptured, v27CaptureRequest(fmt.Sprintf("main-%d", idx), req))
				mu.Unlock()
				return llm.FakeStreamStep{
					Chunks: []string{fmt.Sprintf("已收到第%d条消息，按结论优先原则回复完毕。", idx)},
					Usage:  llm.TokenUsage{InputTokens: 150, OutputTokens: 25},
				}
			}
		},
	})

	// Seed a procedural rule so procedural_snapshot is captured on Epoch Turn 1.
	const procRule = "以后每次回复都必须先给出核心结论再展开细节"
	_, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:     env.ownerID,
		Scope:      protocol.MemoryScopeGlobal,
		Content:    procRule,
		MemoryKind: store.MemoryKindProcedural,
		Source:     protocol.MemorySourceManual,
		Actor:      protocol.MemoryActorUser,
		IsPinned:   true,
	})
	if err != nil {
		t.Fatalf("Upsert procedural rule: %v", err)
	}

	// Segment 1: 5 turns discussing "星火项目的 PostgreSQL 分区方案".
	for i := 1; i <= 5; i++ {
		env.sendChatTurn(t, env.ownerToken, env.bot.ID,
			fmt.Sprintf("星火项目的 PostgreSQL 分区方案第%d轮：按 created_at 按月做 range partition，归档冷分区到 s3_archive。", i))
		env.clock.Advance(time.Minute)
	}
	seg1 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)

	// Advance 45m -> Epoch Turn 1 switches to Kyoto travel planning!
	env.clock.Set(seg1.LastUserInteractionAt.Add(45 * time.Minute))
	mu.Lock()
	epochStartIdx := len(mainCaptured)
	mu.Unlock()

	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "帮我制定下周去日本京都五日游的美食和神社路线安排。")
	seg2 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if seg2.ID == seg1.ID {
		t.Fatalf("expected Epoch Turn 1 to switch from %s to new segment", seg1.ID)
	}

	// Verify Epoch Turn 1 ReanchorReason == "idle_topic_switch", <prev_topic_summary>, and latest procedural_snapshot.
	if !env.logs.ContainsSubstring("reanchor_reason=idle_topic_switch") {
		t.Fatalf("expected reanchor_reason=idle_topic_switch in Turn 1 KV-cache metrics log")
	}
	if len(seg2.RoutingMeta) == 0 {
		t.Fatalf("expected RoutingMeta on new segment after idle topic switch")
	}
	if !strings.Contains(seg2.ProceduralSnapshot, procRule) {
		t.Fatalf("expected latest procedural_snapshot on new epoch segment, got %q", seg2.ProceduralSnapshot)
	}
	mu.Lock()
	epochTurn1 := mainCaptured[epochStartIdx]
	mu.Unlock()
	if !strings.Contains(epochTurn1.Req.SystemPrefix, procRule) {
		t.Fatalf("expected procedural_snapshot %q in Epoch Turn 1 SystemPrefix", procRule)
	}
	if len(epochTurn1.Req.Messages) == 0 || !strings.Contains(epochTurn1.Req.Messages[0].CombinedText(), "<prev_topic_summary>") {
		t.Fatalf("expected <prev_topic_summary> on Epoch Turn 1 message")
	}

	// Run async topic_compact right after Turn 1 so oldSeg.Summary & SearchTokens get updated in DB!
	// This MUST NOT mutate Epoch Turn 1's frozen prefix on Turns 2..15!
	env.drainWorkerJobs(t, env.clock.Now().Add(time.Second), 10)
	reloadedOld, err := env.store.GetTopicSegmentByID(ctx, env.ownerID, seg1.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID old: %v", err)
	}
	if !strings.Contains(reloadedOld.Summary, "PostgreSQL") || strings.TrimSpace(reloadedOld.SearchTokens) == "" {
		t.Fatalf("expected async topic_compact to populate oldSeg.Summary & SearchTokens, got summary=%q tokens=%q",
			reloadedOld.Summary, reloadedOld.SearchTokens)
	}

	// Run Turns 2..15 in the new epoch (15 turns total); Turn 3 explicitly asks about the old topic!
	for turn := 2; turn <= 15; turn++ {
		env.clock.Advance(2 * time.Minute)
		var prompt string
		if turn == 3 {
			prompt = "顺便回忆一下我们之前讨论过的星火项目的 PostgreSQL 分区方案具体是怎么设计的？"
		} else {
			prompt = fmt.Sprintf("京都行程第%d轮细化：清水寺、伏见稻荷和岚山交通衔接。", turn)
		}
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, prompt)
	}

	mu.Lock()
	epochCalls := append([]v27CapturedCall(nil), mainCaptured[epochStartIdx:]...)
	mu.Unlock()
	if len(epochCalls) != 15 {
		t.Fatalf("expected exactly 15 main calls in new epoch, got %d", len(epochCalls))
	}

	// Assert V2.7 KV-cache 100% byte-identical prefix invariance across ALL 15 turns!
	for i := 1; i < len(epochCalls); i++ {
		prev := epochCalls[i-1]
		curr := epochCalls[i]
		// Every new user message on Turns 2..15 MUST NEVER re-emit <prev_topic_summary>!
		newestMsg := curr.Req.Messages[len(curr.Req.Messages)-1].CombinedText()
		if strings.Contains(newestMsg, "<prev_topic_summary>") {
			t.Fatalf("Epoch Turn %d MUST NOT re-emit <prev_topic_summary>:\n%s", i+1, newestMsg)
		}
		// Prefix messages [0..len(prev.Messages)-1], SystemPrefix, and Tools MUST be 100% byte-identical!
		v27AssertPrefixIdentical(t, prev, curr, len(prev.MessageHash), fmt.Sprintf("Epoch Turn %d vs Turn %d", i+1, i))
	}

	// Assert Turn 3 cross-segment V2.8 recall injected old segment summary AND historical messages into <retrieved_context ...>!
	turn3Msg := epochCalls[2].Req.Messages[len(epochCalls[2].Req.Messages)-1].CombinedText()
	if !strings.Contains(turn3Msg, "<retrieved_context") || !strings.Contains(turn3Msg, "</retrieved_context>") {
		t.Fatalf("Epoch Turn 3 asking about old topic MUST trigger V2.8 cross-segment recall into <retrieved_context>, got:\n%s", turn3Msg)
	}
	if !strings.Contains(turn3Msg, "[Historical Topic Segment") || !strings.Contains(turn3Msg, "[Historical user Message") {
		t.Fatalf("Epoch Turn 3 <retrieved_context> MUST contain both old segment summary and historical message, got:\n%s", turn3Msg)
	}
	if !strings.Contains(turn3Msg, "PostgreSQL") || !strings.Contains(turn3Msg, "星火") {
		t.Fatalf("Epoch Turn 3 <retrieved_context> MUST contain recalled old-segment content about 星火/PostgreSQL, got:\n%s", turn3Msg)
	}
}

// =============================================================================
// 5. TestV29_E2E_ScheduledTaskIsolationAndMultiTenantBoundary
// =============================================================================
func TestV29_E2E_ScheduledTaskIsolationAndMultiTenantBoundary(t *testing.T) {
	ctx := context.Background()
	const (
		briefingMarker = "UNATTENDED_BRIEFING_MARKER_888"
		tenantASecret  = "TENANT_A_ALPHA_SECRET_999"
		tenantBSecret  = "TENANT_B_BETA_TOPIC_777"
	)

	var (
		mu              sync.Mutex
		auxReqs         []llm.StreamRequest
		mainReqsByUser  = map[string][]llm.StreamRequest{}
		compactLLMCalls int
		nextSchedReply  = "早安简报：今日晴天 22°C，" + briefingMarker
	)
	env := newV29E2EEnv(t, v29EnvOptions{
		StartTime:           time.Date(2026, 6, 19, 20, 0, 0, 0, time.UTC),
		ConfigureAuxModel:   true,
		ConfigureCompactMod: true,
		Handler: func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			mu.Lock()
			defer mu.Unlock()
			switch req.Model.ProviderModelID {
			case v29AuxProviderModelID, v29CompactProviderModelID:
				if isV29PreheatReq(req) {
					// Echo tenant-scoped summary based only on what was passed in the prompt!
					pText := req.Messages[0].CombinedText()
					if strings.Contains(pText, briefingMarker) {
						return llm.FakeStreamStep{Chunks: []string{"POLLUTED:" + briefingMarker}}
					}
					if strings.Contains(pText, tenantASecret) {
						return llm.FakeStreamStep{Chunks: []string{"摘要：" + tenantASecret + " 数据库迁移进展。"}, Usage: llm.TokenUsage{InputTokens: 90, OutputTokens: 20}}
					}
					return llm.FakeStreamStep{Chunks: []string{"摘要：" + tenantBSecret + " 供应链优化。"}, Usage: llm.TokenUsage{InputTokens: 90, OutputTokens: 20}}
				}
				if isV29CompactReq(req) {
					compactLLMCalls++
					return llm.FakeStreamStep{
						Chunks: []string{`{"summary":"FALLBACK_COMPACT","key_entities":[]}`},
						Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 20},
					}
				}
				if isV29DecisionReq(req) {
					auxReqs = append(auxReqs, req)
					return llm.FakeStreamStep{
						Chunks: []string{`{"related":false,"reason":"different topic"}`},
						Usage:  llm.TokenUsage{InputTokens: 70, OutputTokens: 12},
					}
				}
				return llm.FakeStreamStep{
					Chunks: []string{`{"queries":[],"memories":[]}`},
					Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 6},
				}
			default:
				// Scheduled turn detection by prompt content.
				if len(req.Messages) > 0 && strings.Contains(req.Messages[len(req.Messages)-1].CombinedText(), "定时任务") {
					return llm.FakeStreamStep{
						Chunks: []string{nextSchedReply},
						Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 18},
					}
				}
				// Track main requests by tenant hint for isolation verification.
				joined := req.SystemPrefix
				for _, m := range req.Messages {
					joined += "\n" + m.CombinedText()
				}
				if strings.Contains(joined, "TenantB") {
					mainReqsByUser["B"] = append(mainReqsByUser["B"], req)
				} else {
					mainReqsByUser["A"] = append(mainReqsByUser["A"], req)
				}
				return llm.FakeStreamStep{
					Chunks: []string{"已收到并处理。"},
					Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
				}
			}
		},
	})

	// --- Part A: Scheduled Task Isolation (20:00 chat -> 20:15 preheat -> 08:00 visible + NO_OUTPUT -> 08:10 switch) ---
	for i := 1; i <= 5; i++ {
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("20:00 第%d轮：处理 %s 的核心表结构迁移。", i, tenantASecret))
		env.clock.Advance(time.Minute)
	}
	segA1 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	lastInteractiveAt := *segA1.LastUserInteractionAt

	// Quiet 11m at 20:16 -> topic_preheat succeeds.
	env.drainWorkerJobs(t, env.clock.Advance(11*time.Minute), 10)
	preSegA1, _ := env.store.GetTopicSegmentByID(ctx, env.ownerID, segA1.ID)
	if !strings.Contains(preSegA1.PreheatedSummary, tenantASecret) {
		t.Fatalf("expected preheated summary for User A, got %q", preSegA1.PreheatedSummary)
	}

	// Next morning 08:00: execute visible briefing AND silent NO_OUTPUT scheduled turns!
	morning0800 := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	env.clock.Set(morning0800)
	botAStore, err := env.store.GetBotByID(ctx, env.ownerID, env.bot.ID)
	if err != nil {
		t.Fatalf("GetBotByID: %v", err)
	}

	schedVisible, err := env.app.ChatSvc.ExecuteScheduledTurn(ctx, scheduler.ScheduledTurnInput{
		UserID:        env.ownerID,
		Bot:           botAStore,
		Schedule:      store.Schedule{ID: "sched-morning-briefing", Title: "Morning Briefing", Instruction: "执行定时任务：发送早安天气简报。", Timezone: "UTC"},
		ScheduleRunID: "sr-morning-1",
		ScheduledFor:  morning0800,
	})
	if err != nil || schedVisible.Status == "" {
		t.Fatalf("ExecuteScheduledTurn visible: res=%+v err=%v", schedVisible, err)
	}

	mu.Lock()
	nextSchedReply = "NO_OUTPUT"
	mu.Unlock()
	schedSilent, err := env.app.ChatSvc.ExecuteScheduledTurn(ctx, scheduler.ScheduledTurnInput{
		UserID:        env.ownerID,
		Bot:           botAStore,
		Schedule:      store.Schedule{ID: "sched-silent-check", Title: "Silent Check", Instruction: "执行定时任务：静默巡检无异常则返回 NO_OUTPUT。", Timezone: "UTC"},
		ScheduleRunID: "sr-silent-2",
		ScheduledFor:  morning0800,
	})
	if err != nil {
		t.Fatalf("ExecuteScheduledTurn NO_OUTPUT: res=%+v err=%v", schedSilent, err)
	}

	// Assert LastUserInteractionAt was NOT polluted by either scheduled turn!
	segAfterSched := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if segAfterSched.LastUserInteractionAt == nil || !segAfterSched.LastUserInteractionAt.Equal(lastInteractiveAt) {
		t.Fatalf("scheduled turns MUST NOT pollute LastUserInteractionAt: want %v, got %v",
			lastInteractiveAt, segAfterSched.LastUserInteractionAt)
	}
	if strings.Contains(segAfterSched.PreheatedSummary, briefingMarker) {
		t.Fatalf("scheduled briefing polluted PreheatedSummary: %q", segAfterSched.PreheatedSummary)
	}

	// At 08:10 (only 10m after 08:00 briefing, but 12h+ after 20:04 interactive turn!):
	// Send a new topic -> MUST pass L0 (>=30m), invoke L2 without briefingMarker in <recent_turns>, and soft-switch!
	env.clock.Set(morning0800.Add(10 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "早上好，帮我安排下周末亲子公园野餐的装备清单。")
	segA2 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	if segA2.ID == segA1.ID {
		t.Fatalf("at 08:10 (12h+ after 20:04 user turn, 10m after 08:00 briefing), expected soft-switch away from %s", segA1.ID)
	}

	mu.Lock()
	if len(auxReqs) == 0 {
		mu.Unlock()
		t.Fatalf("expected L2 aux request at 08:10")
	}
	l2PromptA := auxReqs[len(auxReqs)-1].Messages[0].CombinedText()
	mu.Unlock()
	if strings.Contains(l2PromptA, briefingMarker) {
		t.Fatalf("scheduled briefing MUST NOT pollute L2 <recent_turns>:\n%s", l2PromptA)
	}

	// Drain topic_compact for segA1 (which now has a trailing scheduled broadcast seq after PreheatedThroughSeq!):
	// Thanks to the Stage 3 seam fix, topic_compact MUST still reuse PreheatedSummary with 0 compact LLM calls!
	env.drainWorkerJobs(t, env.clock.Now().Add(time.Second), 10)
	mu.Lock()
	if compactLLMCalls != 0 {
		mu.Unlock()
		t.Fatalf("topic_compact with trailing scheduled broadcast MUST still reuse PreheatedSummary (0 compact LLM calls), got %d", compactLLMCalls)
	}
	mu.Unlock()

	// --- Part B: Multi-Tenant Boundary (User A & User B share extract_model_id with strict (user_id, bot_id) isolation) ---
	userBAuth, botB := env.registerAndApproveUser(t, "tenantb@fairy.test", "TenantBPass123!", "TenantB")
	for i := 1; i <= 5; i++ {
		env.clock.Advance(time.Minute)
		env.sendChatTurn(t, userBAuth.AccessToken, botB.ID, fmt.Sprintf("TenantB 第%d轮：讨论 %s 仓库补货计划。", i, tenantBSecret))
	}
	segB1 := env.mustOpenSegment(t, userBAuth.User.ID, botB.ID)
	// Preheat User B
	env.drainWorkerJobs(t, env.clock.Advance(11*time.Minute), 10)
	preSegB1, _ := env.store.GetTopicSegmentByID(ctx, userBAuth.User.ID, segB1.ID)
	if strings.Contains(preSegB1.PreheatedSummary, tenantASecret) {
		t.Fatalf("TENANT LEAK: User A secret appeared in User B PreheatedSummary: %q", preSegB1.PreheatedSummary)
	}

	// Switch User B after 45m idle, then query User A's secret from User B (recall isolation check)
	env.clock.Set(segB1.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, userBAuth.AccessToken, botB.ID, "TenantB 换个方向：给我推荐几本经济学入门书。")
	env.drainWorkerJobs(t, env.clock.Now().Add(time.Second), 10)

	env.clock.Advance(2 * time.Minute)
	env.sendChatTurn(t, userBAuth.AccessToken, botB.ID, "TenantB 请查一下 "+tenantASecret+" 的核心表结构迁移。")

	mu.Lock()
	defer mu.Unlock()
	// Check User B's L2 prompt contains ZERO Tenant A secret.
	lastAuxB := auxReqs[len(auxReqs)-1].Messages[0].CombinedText()
	if strings.Contains(lastAuxB, tenantASecret) {
		t.Fatalf("TENANT LEAK: User A secret appeared in User B L2 prompt:\n%s", lastAuxB)
	}
	// Check all User B main requests contain ZERO Tenant A secret (except the query string User B itself typed in the last turn, check <prev_topic_summary> and <retrieved_context> specifically).
	for idx, reqB := range mainReqsByUser["B"] {
		if strings.Contains(reqB.SystemPrefix, tenantASecret) {
			t.Fatalf("TENANT LEAK: User A secret in User B SystemPrefix (call %d)", idx)
		}
		for _, m := range reqB.Messages {
			txt := m.CombinedText()
			if strings.Contains(extractPrevTopicSummaryBlock(txt), tenantASecret) {
				t.Fatalf("TENANT LEAK: User A secret in User B <prev_topic_summary>")
			}
			if rcStart := strings.Index(txt, "<retrieved_context"); rcStart >= 0 {
				if rcEnd := strings.Index(txt[rcStart:], "</retrieved_context>"); rcEnd >= 0 {
					if strings.Contains(txt[rcStart:rcStart+rcEnd], tenantASecret) {
						t.Fatalf("TENANT LEAK: User A secret in User B <retrieved_context>:\n%s", txt[rcStart:rcStart+rcEnd])
					}
				}
			}
		}
	}
}

// =============================================================================
// 6. TestV29_E2E_UsageAccountingZeroUserLeakAndLogRedaction
// =============================================================================
func TestV29_E2E_UsageAccountingZeroUserLeakAndLogRedaction(t *testing.T) {
	ctx := context.Background()
	const (
		secretAPIKey = "AIzaV29RedTeamSecret777"
		secretBearer = "sk-ant-v29-redteam-bearer-888"
		secretUserPI = "USER_SECRET_V29_PII_4242"
	)

	var failAux atomic.Bool
	env := newV29E2EEnv(t, v29EnvOptions{
		StartTime:           time.Date(2026, 6, 21, 10, 0, 0, 0, time.UTC),
		ConfigureAuxModel:   true,
		ConfigureCompactMod: true,
		CaptureDefaultSlog:  true,
		Handler: func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if req.Model.ProviderModelID == v29AuxProviderModelID || req.Model.ProviderModelID == v29CompactProviderModelID {
				if failAux.Load() {
					return llm.FakeStreamStep{
						Err: fmt.Errorf("provider HTTP 500 https://generativelanguage.googleapis.com/v1beta/models?key=%s Authorization: Bearer %s payload=%s",
							secretAPIKey, secretBearer, secretUserPI),
					}
				}
				if isV29PreheatReq(req) {
					return llm.FakeStreamStep{
						Chunks: []string{"预热交接摘要：已完成核心配置与指标核对。"},
						Usage:  llm.TokenUsage{InputTokens: 200, OutputTokens: 40},
					}
				}
				if isV29DecisionReq(req) {
					return llm.FakeStreamStep{
						Chunks: []string{`{"related":false,"reason":"different topic"}`},
						Usage:  llm.TokenUsage{InputTokens: 150, OutputTokens: 25},
					}
				}
				return llm.FakeStreamStep{
					Chunks: []string{`{"queries":[],"memories":[]}`},
					Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 6},
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"好的，已完成回复。"},
				Usage:  llm.TokenUsage{InputTokens: 300, OutputTokens: 50},
			}
		},
	})

	// 1. Generate real usage across chat_main + topic_routing (both preheat and L2 decision)!
	for i := 1; i <= 5; i++ {
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("第%d轮：关于项目成本核算和云资源配额的讨论。", i))
		env.clock.Advance(time.Minute)
	}
	seg1 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	// Run topic_preheat (billed as topic_routing)
	env.drainWorkerJobs(t, env.clock.Advance(11*time.Minute), 10)
	// Advance to 45m idle and send new topic -> triggers L2 decision (billed as topic_routing) + soft switch!
	env.clock.Set(seg1.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "换个方向：请帮我制定下季度团队招聘面试流程。")

	// --- Verify real HTTP GET /v1/admin/usage (unfiltered / background_memory / topic_routing) ---
	respAll, rawAll := env.doJSON(t, http.MethodGet, "/v1/admin/usage", env.ownerToken, nil)
	if respAll.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/usage status=%d body=%s", respAll.StatusCode, string(rawAll))
	}
	admAll := decodeEnvelope[protocol.AdminUsageResponse](t, rawAll).Data

	respBG, rawBG := env.doJSON(t, http.MethodGet, "/v1/admin/usage?call_type=background_memory", env.ownerToken, nil)
	if respBG.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/usage?call_type=background_memory status=%d body=%s", respBG.StatusCode, string(rawBG))
	}
	admBG := decodeEnvelope[protocol.AdminUsageResponse](t, rawBG).Data

	respTR, rawTR := env.doJSON(t, http.MethodGet, "/v1/admin/usage?call_type=topic_routing", env.ownerToken, nil)
	if respTR.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/usage?call_type=topic_routing status=%d body=%s", respTR.StatusCode, string(rawTR))
	}
	admTR := decodeEnvelope[protocol.AdminUsageResponse](t, rawTR).Data

	// Verify topic_routing has >= 1 request (L2 decision) and non-zero cost, AND background_memory includes both topic_routing + context_compact (preheat)!
	if admTR.Total.RequestCount < 1 || admTR.Total.CostUSDMicros <= 0 {
		t.Fatalf("expected >=1 topic_routing call with positive cost, got %+v", admTR.Total)
	}
	if admBG.Total.RequestCount < 2 {
		t.Fatalf("expected background_memory group to include both topic_routing and topic_preheat (context_compact), got %+v", admBG.Total)
	}
	// Verify unfiltered ByCallType["topic_routing"] matches filtered ?call_type=topic_routing 100%!
	var foundTR *protocol.AdminCallTypeUsageRow
	var sumAllTypesCost int64
	var sumAllTypesReqs int64
	for i := range admAll.ByCallType {
		row := admAll.ByCallType[i]
		sumAllTypesCost += row.Summary.CostUSDMicros
		sumAllTypesReqs += row.Summary.RequestCount
		if row.CallType == store.CallTypeTopicRouting {
			r := row
			foundTR = &r
		}
	}
	if foundTR == nil {
		t.Fatalf("expected topic_routing row in unfiltered /v1/admin/usage ByCallType, got %+v", admAll.ByCallType)
	}
	if foundTR.Group != protocol.CallGroupBackgroundMemory {
		t.Fatalf("expected topic_routing group=background_memory, got %q", foundTR.Group)
	}
	if foundTR.Summary.CostUSDMicros != admTR.Total.CostUSDMicros || foundTR.Summary.RequestCount != admTR.Total.RequestCount {
		t.Fatalf("unfiltered topic_routing (%+v) != filtered topic_routing (%+v)", foundTR.Summary, admTR.Total)
	}
	if sumAllTypesCost != admAll.Total.CostUSDMicros || sumAllTypesReqs != admAll.Total.RequestCount {
		t.Fatalf("unfiltered total mismatch: sumByType(cost=%d reqs=%d) != total(cost=%d reqs=%d)",
			sumAllTypesCost, sumAllTypesReqs, admAll.Total.CostUSDMicros, admAll.Total.RequestCount)
	}
	if admBG.Total.CostUSDMicros < admTR.Total.CostUSDMicros || admBG.Total.RequestCount < admTR.Total.RequestCount {
		t.Fatalf("background_memory group (%+v) MUST include topic_routing (%+v)", admBG.Total, admTR.Total)
	}

	// --- Verify real HTTP GET /v1/usage/me aggregates into Background and has ZERO "topic_routing" leak ---
	respMe, rawMe := env.doJSON(t, http.MethodGet, "/v1/usage/me", env.ownerToken, nil)
	if respMe.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/usage/me status=%d body=%s", respMe.StatusCode, string(rawMe))
	}
	if strings.Contains(string(rawMe), "topic_routing") {
		t.Fatalf("USER PRIVACY/API CONTRACT VIOLATION: /v1/usage/me response leaked \"topic_routing\":\n%s", string(rawMe))
	}
	userUsage := decodeEnvelope[protocol.UserUsageResponse](t, rawMe).Data
	if userUsage.AllTime.Background.CostUSDMicros < admTR.Total.CostUSDMicros {
		t.Fatalf("expected /v1/usage/me all_time.background (%d) to include topic_routing (%d)",
			userUsage.AllTime.Background.CostUSDMicros, admTR.Total.CostUSDMicros)
	}
	if userUsage.AllTime.Total.CostUSDMicros != userUsage.AllTime.ChatMain.CostUSDMicros+userUsage.AllTime.Background.CostUSDMicros {
		t.Fatalf("expected /v1/usage/me total (%d) == chat_main (%d) + background (%d)",
			userUsage.AllTime.Total.CostUSDMicros, userUsage.AllTime.ChatMain.CostUSDMicros, userUsage.AllTime.Background.CostUSDMicros)
	}

	// --- Verify Log Redaction & bg_jobs.last_error Sanitization on Secret/PII Failure ---
	failAux.Store(true)
	for i := 1; i <= 4; i++ {
		env.clock.Advance(time.Minute)
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("敏感测试第%d轮：包含 %s 的内部资料。", i, secretUserPI))
	}
	seg2 := env.mustOpenSegment(t, env.ownerID, env.bot.ID)
	// Trigger failing topic_preheat job (both attempts) + failing L2 decision call.
	_, errCount1 := env.drainWorkerJobsAllowError(env.clock.Advance(11*time.Minute), 10)
	_, errCount2 := env.drainWorkerJobsAllowError(env.clock.Advance(5*time.Minute), 10)
	if errCount1+errCount2 == 0 {
		t.Fatalf("expected at least 1 simulated background job error to exercise last_error sanitization")
	}
	env.clock.Set(seg2.LastUserInteractionAt.Add(45 * time.Minute))
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "包含 "+secretUserPI+" 的全新主题，触发 L2 报错路径。")

	// Check EVERY captured slog record for zero leakage of API key, Bearer token, or user PII!
	for _, secret := range []string{secretAPIKey, secretBearer, secretUserPI} {
		if env.logs.ContainsSubstring(secret) {
			t.Fatalf("REDACTION VIOLATION: secret/PII %q leaked into slog output!", secret)
		}
	}
	// Check EVERY bg_job's LastError across all statuses for zero leakage!
	for _, stFilter := range []store.BGJobStatus{store.JobStatusPending, store.JobStatusRunning, store.JobStatusDone, store.JobStatusFailed} {
		jobs, err := env.store.ListJobs(ctx, stFilter)
		if err != nil {
			t.Fatalf("ListJobs(%s): %v", stFilter, err)
		}
		for _, j := range jobs {
			for _, secret := range []string{secretAPIKey, secretBearer, secretUserPI} {
				if strings.Contains(j.LastError, secret) {
					t.Fatalf("REDACTION VIOLATION: secret/PII %q leaked into bg_jobs.last_error (job=%s kind=%s): %q",
						secret, j.ID, j.Kind, j.LastError)
				}
			}
		}
	}
}
