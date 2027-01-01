package context

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func seedRouterModels(t *testing.T, st *store.MemoryStore, setExtract bool) (mainModel, extractModel store.Model) {
	t.Helper()
	ctx := stdctx.Background()
	var err error
	mainModel, err = st.CreateModel(ctx, store.Model{
		ID:                "model-main-chat",
		Provider:          protocol.ProviderAnthropic,
		ProviderModelID:   "claude-sonnet-4",
		DisplayName:       "Claude Sonnet 4",
		SupportsTools:     true,
		SupportsCaching:   true,
		ContextWindow:     200000,
		MaxOutputTokens:   4096,
		PriceInputMicros:  3000000,
		PriceOutputMicros: 15000000,
		IsDefault:         true,
		IsEnabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateModel main: %v", err)
	}
	extractModel, err = st.CreateModel(ctx, store.Model{
		ID:                "model-extract-fast",
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "gpt-4o-mini",
		DisplayName:       "GPT-4o Mini",
		SupportsTools:     true,
		ContextWindow:     128000,
		MaxOutputTokens:   4096,
		PriceInputMicros:  150000,
		PriceOutputMicros: 600000,
		IsDefault:         false,
		IsEnabled:         false, // Fairy V1.7: secondary extract model is commonly is_enabled=false
	})
	if err != nil {
		t.Fatalf("CreateModel extract: %v", err)
	}
	if setExtract {
		raw, _ := json.Marshal(extractModel.ID)
		if _, err := st.SetSetting(ctx, "extract_model_id", raw); err != nil {
			t.Fatalf("SetSetting extract_model_id: %v", err)
		}
	}
	return mainModel, extractModel
}

func makeRegularHistory(segID string, baseTime time.Time, turns int) []store.Message {
	msgs := make([]store.Message, 0, turns*2)
	var seq int64
	for i := 1; i <= turns; i++ {
		seq++
		uid := fmt.Sprintf("u-%d", i)
		sid := segID
		msgs = append(msgs, store.Message{
			ID:             uid,
			UserID:         "user-1",
			BotID:          "bot-1",
			Seq:            seq,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("Discussion turn %d about PostgreSQL partitioning", i),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &sid,
			TokenCount:     60,
			CreatedAt:      baseTime.Add(time.Duration(i) * time.Minute),
		})
		seq++
		parent := uid
		msgs = append(msgs, store.Message{
			ID:                  fmt.Sprintf("a-%d", i),
			UserID:              "user-1",
			BotID:               "bot-1",
			Seq:                 seq,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("Reply %d covering partition keys and range pruning", i),
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: &parent,
			TopicSegmentID:      &sid,
			TokenCount:          80,
			CreatedAt:           baseTime.Add(time.Duration(i)*time.Minute + 10*time.Second),
		})
	}
	return msgs
}

func TestIdleTopicRouter_L0Gates(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, _ = seedRouterModels(t, st, true)

	var l2Calls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		l2Calls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{`{"related":false}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)

	ir := NewIdleTopicRouter(st, router, nil, realtime.NewMemoryStateCache())
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	t.Run("idle_below_30m_29m59s_zero_l2_calls", func(t *testing.T) {
		l2Calls.Store(0)
		lastAt := t0
		seg := &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &lastAt}
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   seg,
			ActiveHistory: makeRegularHistory("seg-1", t0.Add(-10*time.Minute), 4),
			UserMessage:   store.Message{ID: "u-new", Seq: 9, Content: "周末去哪里玩？"},
			Now:           t0.Add(29*time.Minute + 59*time.Second),
		})
		if dec.Switch || dec.Reason != "l0_below_threshold" {
			t.Fatalf("expected l0_below_threshold keep, got %+v", dec)
		}
		if l2Calls.Load() != 0 {
			t.Fatalf("expected 0 L2 calls, got %d", l2Calls.Load())
		}
	})

	t.Run("low_volume_3_turns_under_2000_tokens_zero_l2_calls", func(t *testing.T) {
		l2Calls.Store(0)
		lastAt := t0
		seg := &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 6, LastUserInteractionAt: &lastAt}
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   seg,
			ActiveHistory: makeRegularHistory("seg-1", t0.Add(-10*time.Minute), 3),
			UserMessage:   store.Message{ID: "u-new", Seq: 7, Content: "周末去哪里玩？"},
			Now:           t0.Add(3 * time.Hour),
		})
		if dec.Switch || dec.Reason != "l0_below_threshold" {
			t.Fatalf("expected l0_below_threshold keep for short segment, got %+v", dec)
		}
		if l2Calls.Load() != 0 {
			t.Fatalf("expected 0 L2 calls, got %d", l2Calls.Load())
		}
	})

	t.Run("compacted_segment_with_only_2_tail_turns_passes_l0", func(t *testing.T) {
		l2Calls.Store(0)
		lastAt := t0
		seg := &store.TopicSegment{
			ID:                    "seg-compacted",
			Status:                store.TopicSegmentOpen,
			StartSeq:              1,
			EndSeq:                50,
			CompactedThroughSeq:   46,
			CompactionSummary:     "Earlier long architecture discussion.",
			LastUserInteractionAt: &lastAt,
		}
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   seg,
			ActiveHistory: makeRegularHistory("seg-compacted", t0.Add(-5*time.Minute), 2),
			UserMessage:   store.Message{ID: "u-new", Seq: 51, Content: "帮我查下杭州天气"},
			Now:           t0.Add(2 * time.Hour),
		})
		if !dec.Switch || dec.Reason != "l2_unrelated" || l2Calls.Load() != 1 {
			t.Fatalf("expected compacted segment to pass L0 and switch via L2, got dec=%+v calls=%d", dec, l2Calls.Load())
		}
	})

	t.Run("clock_skew_future_last_interaction_clamped_to_zero", func(t *testing.T) {
		l2Calls.Store(0)
		futureAt := t0.Add(2 * time.Hour)
		seg := &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &futureAt}
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   seg,
			ActiveHistory: makeRegularHistory("seg-1", t0.Add(-10*time.Minute), 4),
			UserMessage:   store.Message{ID: "u-new", Seq: 9, Content: "全新话题"},
			Now:           t0,
		})
		if dec.Switch || dec.Reason != "l0_below_threshold" || dec.IdleDuration != 0 {
			t.Fatalf("expected clock skew clamped to 0 keep, got %+v", dec)
		}
		if l2Calls.Load() != 0 {
			t.Fatalf("expected 0 L2 calls on clock skew, got %d", l2Calls.Load())
		}
	})

	t.Run("fallback_clock_ignores_unattended_scheduled_broadcast", func(t *testing.T) {
		l2Calls.Store(0)
		hist := makeRegularHistory("seg-1", t0.Add(-2*time.Hour), 4)
		// Append an unattended scheduled assistant broadcast 2 minutes ago (ParentUserMessageID == nil).
		sid := "seg-1"
		hist = append(hist, store.Message{
			ID:                  "sched-broadcast-1",
			UserID:              "user-1",
			BotID:               "bot-1",
			Seq:                 9,
			Role:                protocol.MessageRoleAssistant,
			Content:             "Morning briefing: weather is sunny.",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: nil,
			TopicSegmentID:      &sid,
			CreatedAt:           t0.Add(-2 * time.Minute),
		})
		// Legacy segment with nil LastUserInteractionAt must ignore sched-broadcast-1!
		seg := &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 9, LastUserInteractionAt: nil}
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   seg,
			ActiveHistory: hist,
			UserMessage:   store.Message{ID: "u-new", Seq: 10, Content: "帮我规划周末去京都的行程"},
			Now:           t0,
		})
		if !dec.Switch || dec.IdleDuration < time.Hour {
			t.Fatalf("expected unattended broadcast to be ignored for idle clock, got %+v", dec)
		}
	})

	t.Run("policy_disabled_skips_all_routing", func(t *testing.T) {
		l2Calls.Store(0)
		_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":false}`))
		defer func() {
			_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":true}`))
		}()
		lastAt := t0.Add(-48 * time.Hour)
		seg := &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &lastAt}
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   seg,
			ActiveHistory: makeRegularHistory("seg-1", t0.Add(-49*time.Hour), 5),
			UserMessage:   store.Message{ID: "u-new", Seq: 9, Content: "全新话题"},
			Now:           t0,
		})
		if dec.Switch || dec.Reason != "disabled" || l2Calls.Load() != 0 {
			t.Fatalf("expected disabled keep with 0 calls, got %+v calls=%d", dec, l2Calls.Load())
		}
	})
}

func TestIdleTopicRouter_L1MatrixAndP4BoundaryCases(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, _ = seedRouterModels(t, st, true)

	// Create a closed old segment + message to verify P2 distinguishes active vs closed quote target.
	closedSeg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID: "seg-old-closed", UserID: "user-1", BotID: "bot-1", StartSeq: 1, EndSeq: 2, Status: store.TopicSegmentClosed,
	})
	oldSegID := closedSeg.ID
	oldQuotedMsg, _ := st.CreateMessage(ctx, store.Message{
		ID: "msg-in-old-closed", UserID: "user-1", BotID: "bot-1", Seq: 2,
		Role: protocol.MessageRoleAssistant, Content: "old closed topic", Status: protocol.MessageStatusCompleted, TopicSegmentID: &oldSegID,
	})

	var l2Calls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		l2Calls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{`{"related":false}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)

	ir := NewIdleTopicRouter(st, router, nil, realtime.NewMemoryStateCache())
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	makeInput := func(idle time.Duration, content string) IdleRouteInput {
		lastAt := t0.Add(-idle)
		return IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   &store.TopicSegment{ID: "seg-active", Status: store.TopicSegmentOpen, StartSeq: 10, EndSeq: 18, LastUserInteractionAt: &lastAt},
			ActiveHistory: makeRegularHistory("seg-active", t0.Add(-idle-10*time.Minute), 4),
			UserMessage:   store.Message{ID: "u-curr", Seq: 19, Content: content},
			Now:           t0,
		}
	}

	// P1: Workflow resume (pending approvals, converged questions, unattended) — never split even at 48h.
	t.Run("P1_pending_approvals_48h_keep", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(48*time.Hour, "确认执行")
		in.HasPendingApprovals = true
		dec, _ := ir.Evaluate(ctx, in)
		if dec.Switch || dec.Reason != "l1_workflow_resume" || l2Calls.Load() != 0 {
			t.Fatalf("expected l1_workflow_resume, got %+v calls=%d", dec, l2Calls.Load())
		}
	})
	t.Run("P1_converged_questions_48h_keep", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(48*time.Hour, "选方案B")
		in.ConvergedQuestions = []store.ToolQuestion{{ID: "q-1"}}
		dec, _ := ir.Evaluate(ctx, in)
		if dec.Switch || dec.Reason != "l1_workflow_resume" || l2Calls.Load() != 0 {
			t.Fatalf("expected l1_workflow_resume, got %+v calls=%d", dec, l2Calls.Load())
		}
	})
	t.Run("P1_unattended_48h_keep", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(48*time.Hour, "帮我查一下今天日程")
		in.Unattended = true
		dec, _ := ir.Evaluate(ctx, in)
		if dec.Switch || dec.Reason != "l1_workflow_resume" || l2Calls.Load() != 0 {
			t.Fatalf("expected l1_workflow_resume, got %+v calls=%d", dec, l2Calls.Load())
		}
	})

	// P2: Quote in active segment (48h) -> KEEP; quote in closed old segment (48h) -> NOT P2 -> P5 SWITCH.
	t.Run("P2_quote_active_segment_48h_keep", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(48*time.Hour, "这块我还是没懂")
		replyID := "a-2"
		in.UserMessage.ReplyToMessageID = &replyID
		dec, _ := ir.Evaluate(ctx, in)
		if dec.Switch || dec.Reason != "l1_quote_active_segment" || l2Calls.Load() != 0 {
			t.Fatalf("expected l1_quote_active_segment, got %+v calls=%d", dec, l2Calls.Load())
		}
	})
	t.Run("P2_quote_closed_old_segment_48h_switches_via_P5", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(48*time.Hour, "帮我看看东京天气")
		replyID := oldQuotedMsg.ID
		in.UserMessage.ReplyToMessageID = &replyID
		dec, _ := ir.Evaluate(ctx, in)
		if !dec.Switch || dec.Reason != "l1_long_idle_switch" || l2Calls.Load() != 0 {
			t.Fatalf("expected P5 long_idle_switch when quoting closed old segment, got %+v calls=%d", dec, l2Calls.Load())
		}
	})

	// P3: Pure attachment supplement.
	t.Run("P3_empty_text_with_screenshot_1h_keep", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(1*time.Hour, "")
		in.HasEphemeralScreenshot = true
		dec, _ := ir.Evaluate(ctx, in)
		if dec.Switch || dec.Reason != "l1_attachment_supplement" || l2Calls.Load() != 0 {
			t.Fatalf("expected l1_attachment_supplement, got %+v calls=%d", dec, l2Calls.Load())
		}
	})
	t.Run("P3_attachment_with_new_topic_text_goes_to_L2", func(t *testing.T) {
		l2Calls.Store(0)
		in := makeInput(2*time.Hour, "帮我分析这份机票行程单并规划周末出游路线")
		in.CurrentAttachments = []store.Attachment{{ID: "att-1", Filename: "flight.pdf", SummaryPlaceholder: "[PDF: flight.pdf]"}}
		dec, _ := ir.Evaluate(ctx, in)
		if !dec.Switch || dec.Reason != "l2_unrelated" || l2Calls.Load() != 1 {
			t.Fatalf("expected attachment with long new-topic text to invoke L2, got %+v calls=%d", dec, l2Calls.Load())
		}
	})

	// P4 & P5 full boundary matrix from arch §3.4.
	cases := []struct {
		name       string
		idle       time.Duration
		text       string
		wantSwitch bool
		wantReason string
		wantL2     int32
	}{
		{"short_followup_cn_continue", 2 * time.Hour, "继续", false, "l1_referential_continuation", 0},
		{"short_followup_cn_elaborate", 2 * time.Hour, "展开讲讲", false, "l1_referential_continuation", 0},
		{"short_followup_cn_wrong", 2 * time.Hour, "不对", false, "l1_referential_continuation", 0},
		{"short_followup_en_why", 2 * time.Hour, "why?", false, "l1_referential_continuation", 0},
		{"strong_ref_cn_above", 5 * time.Hour, "把上面那个 SQL 改成带分页的", false, "l1_referential_continuation", 0},
		{"ref_en_fix_it", 3 * time.Hour, "fix it please", false, "l1_referential_continuation", 0},
		{"ref_cn_over_24h_asks_l2", 30 * time.Hour, "接着昨天那个方案把接口文档补全", true, "l2_unrelated", 1},
		{"generic_zhege_not_short_circuited", 2 * time.Hour, "这个周末去上海玩有什么推荐？", true, "l2_unrelated", 1},
		{"generic_en_this_over_24h_p5_switch", 26 * time.Hour, "What is the weather in Tokyo this week?", true, "l1_long_idle_switch", 0},
		{"pm720_header_stripped_over_24h_p5_switch", 26 * time.Hour, "[Message sent-at: 2026-12-28 09:00 UTC]\n帮我写一封请假邮件", true, "l1_long_idle_switch", 0},
		{"long_sentence_edit_verb_not_short_circuited", 2 * time.Hour, "我打算写一个 Go 爬虫抓取招聘信息，顺便帮我改一下我的个人英文简历格式和排版细节，谢谢", true, "l2_unrelated", 1},
		{"ascii_word_boundary_moreover_not_short_circuited", 26 * time.Hour, "moreover I want to book a hotel in Osaka", true, "l1_long_idle_switch", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l2Calls.Store(0)
			dec, _ := ir.Evaluate(ctx, makeInput(tc.idle, tc.text))
			if dec.Switch != tc.wantSwitch || dec.Reason != tc.wantReason || l2Calls.Load() != tc.wantL2 {
				t.Fatalf("case %s: got switch=%v reason=%q l2=%d, want switch=%v reason=%q l2=%d",
					tc.name, dec.Switch, dec.Reason, l2Calls.Load(), tc.wantSwitch, tc.wantReason, tc.wantL2)
			}
		})
	}
}

func TestIdleTopicRouter_L1P5_WorksWithoutExtractModel_AndNeverFallsBackToMainModel(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	// Configure ONLY main chat model; extract_model_id is NOT set.
	_, _ = seedRouterModels(t, st, false)

	var anyLLMCalls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		anyLLMCalls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{`{"related":false}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)

	ir := NewIdleTopicRouter(st, router, nil, realtime.NewMemoryStateCache())
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 1. 2h idle without extract_model_id -> conservative KEEP, ZERO calls to main model!
	last2h := t0.Add(-2 * time.Hour)
	dec2h, _ := ir.Evaluate(ctx, IdleRouteInput{
		UserID:        "user-1",
		BotID:         "bot-1",
		OpenSegment:   &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &last2h},
		ActiveHistory: makeRegularHistory("seg-1", t0.Add(-3*time.Hour), 4),
		UserMessage:   store.Message{ID: "u-9", Seq: 9, Content: "周末去杭州旅游有什么建议？"},
		Now:           t0,
	})
	if dec2h.Switch || dec2h.Reason != "l2_no_decision_model" || anyLLMCalls.Load() != 0 {
		t.Fatalf("expected l2_no_decision_model with 0 main model calls, got dec=%+v calls=%d", dec2h, anyLLMCalls.Load())
	}

	// 2. 26h idle without extract_model_id -> 0ms deterministic P5 SWITCH, still 0 LLM calls!
	last26h := t0.Add(-26 * time.Hour)
	dec26h, _ := ir.Evaluate(ctx, IdleRouteInput{
		UserID:        "user-1",
		BotID:         "bot-1",
		OpenSegment:   &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &last26h},
		ActiveHistory: makeRegularHistory("seg-1", t0.Add(-27*time.Hour), 4),
		UserMessage:   store.Message{ID: "u-9", Seq: 9, Content: "周末去杭州旅游有什么建议？"},
		Now:           t0,
	})
	if !dec26h.Switch || dec26h.Reason != "l1_long_idle_switch" || anyLLMCalls.Load() != 0 {
		t.Fatalf("expected P5 0ms switch without extract_model_id, got dec=%+v calls=%d", dec26h, anyLLMCalls.Load())
	}
}

func TestIdleTopicRouter_L2ContractSanitizationJSONBillingAndCircuitBreaker(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, extModel := seedRouterModels(t, st, true)
	usageSvc := usage.NewService(st)
	cache := realtime.NewMemoryStateCache()

	// Speed up timeout test with 300ms policy timeout (valid lower bound).
	_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":true,"timeout_ms":300,"circuit_failures":3,"circuit_cooldown_minutes":30}`))

	var (
		mu       sync.Mutex
		lastReq  llm.StreamRequest
		nextStep func(req llm.StreamRequest) llm.FakeStreamStep
		callCnt  atomic.Int32
	)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		callCnt.Add(1)
		mu.Lock()
		lastReq = req
		fn := nextStep
		mu.Unlock()
		return fn(req)
	}
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)

	ir := NewIdleTopicRouter(st, router, usageSvc, cache)
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	makeInput := func(now time.Time, userText string) IdleRouteInput {
		lastAt := now.Add(-2 * time.Hour)
		hist := makeRegularHistory("seg-1", lastAt.Add(-10*time.Minute), 4)
		// Pollute history with XML tags, sent-at header, and an unattended scheduled broadcast.
		hist[len(hist)-2].Content = "<hot_memories>TOP_SECRET_HOT_MEM</hot_memories>\n[Message sent-at: 2026-12-28 09:50 UTC]\n讨论 PostgreSQL 分区键设计"
		sid := "seg-1"
		hist = append(hist, store.Message{
			ID:                  "sched-ignore",
			UserID:              "user-1",
			BotID:               "bot-1",
			Seq:                 99,
			Role:                protocol.MessageRoleAssistant,
			Content:             "SCHEDULED_MORNING_NOISE_SHOULD_NOT_APPEAR",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: nil,
			TopicSegmentID:      &sid,
			CreatedAt:           now.Add(-5 * time.Minute),
		})
		return IdleRouteInput{
			UserID: "user-1",
			BotID:  "bot-1",
			OpenSegment: &store.TopicSegment{
				ID:                    "seg-1",
				Status:                store.TopicSegmentOpen,
				StartSeq:              1,
				EndSeq:                8,
				PreheatedSummary:      "Preheated PG partitioning summary",
				LastUserInteractionAt: &lastAt,
			},
			ActiveHistory: hist,
			AttachmentsByMsgID: map[string][]store.Attachment{
				"u-4": {{
					ID:                 "att-doc",
					Filename:           "schema.sql",
					ExtractedText:      "RAW_FULL_DOCUMENT_TEXT_MUST_NEVER_BE_SENT",
					SummaryPlaceholder: "[Document: schema.sql]",
				}},
			},
			UserMessage: store.Message{
				ID:      "u-curr",
				Seq:     100,
				Content: "<retrieved_context>INJECTED_BLOCK</retrieved_context>\n[Message sent-at: 2026-12-28 12:00 UTC]\n" + userText,
			},
			CurrentAttachments: []store.Attachment{{
				ID:                 "att-img",
				Filename:           "ticket.png",
				SummaryPlaceholder: "[Image: ticket.png]",
			}},
			Now: now,
		}
	}

	// 1. Contract verification: DisableThinking=true, Temperature=0, MaxTokens=32, sanitized prompt, code-fenced JSON, async billing.
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Chunks: []string{"```json\n{\"related\": false}\n```"},
			Usage:  llm.TokenUsage{InputTokens: 210, OutputTokens: 8},
		}
	}
	mu.Unlock()

	dec, _ := ir.Evaluate(ctx, makeInput(t0, "周末去杭州旅游有什么酒店推荐？"))
	if !dec.Switch || dec.Reason != "l2_unrelated" {
		t.Fatalf("expected l2_unrelated switch, got %+v", dec)
	}
	mu.Lock()
	req := lastReq
	mu.Unlock()
	if !req.DisableThinking {
		t.Fatalf("expected DisableThinking == true")
	}
	if req.Temperature == nil || *req.Temperature != 0.0 {
		t.Fatalf("expected Temperature == 0.0, got %v", req.Temperature)
	}
	if req.MaxTokens != 32 {
		t.Fatalf("expected MaxTokens == 32, got %d", req.MaxTokens)
	}
	if req.Model.ID != extModel.ID {
		t.Fatalf("expected extract model %q, got %q", extModel.ID, req.Model.ID)
	}
	prompt := req.Messages[0].Content
	for _, forbidden := range []string{"TOP_SECRET_HOT_MEM", "RAW_FULL_DOCUMENT_TEXT_MUST_NEVER_BE_SENT", "SCHEDULED_MORNING_NOISE_SHOULD_NOT_APPEAR", "INJECTED_BLOCK", "Message sent-at"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("L2 prompt leaked forbidden content %q:\n%s", forbidden, prompt)
		}
	}
	for _, required := range []string{"Preheated PG partitioning summary", "讨论 PostgreSQL 分区键设计", "[Document: schema.sql]", "[Image: ticket.png]", "周末去杭州旅游有什么酒店推荐"} {
		if !strings.Contains(prompt, required) {
			t.Fatalf("L2 prompt missing expected sanitized content %q:\n%s", required, prompt)
		}
	}

	// Wait briefly for async usage recording under CallTypeTopicRouting.
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{CallTypes: []protocol.UsageCallType{store.CallTypeTopicRouting}})
		if len(entries) > 0 {
			if entries[0].InputTokens != 210 || entries[0].OutputTokens != 8 {
				t.Fatalf("unexpected topic_routing usage entry: %+v", entries[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for async topic_routing usage entry")
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 2. Strict *bool JSON parsing checks: {}, {"related":null}, garbage -> keep & count as failures -> opens 3-fail circuit!
	// Capture slog output to verify ZERO leak of secrets or user PII.
	var logBuf bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(oldLogger)

	// Failure 1: empty JSON {} (must NOT default-false into switch!)
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep { return llm.FakeStreamStep{Chunks: []string{`{}`}} }
	mu.Unlock()
	if d, _ := ir.Evaluate(ctx, makeInput(t0, "SECRET_USER_PII_999 看看天气")); d.Switch || d.Reason != "l2_parse_fallback" {
		t.Fatalf("expected l2_parse_fallback for {}, got %+v", d)
	}

	// Failure 2: {"related":null}
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep {
		return llm.FakeStreamStep{Chunks: []string{`{"related":null}`}}
	}
	mu.Unlock()
	if d, _ := ir.Evaluate(ctx, makeInput(t0, "SECRET_USER_PII_999 看看天气")); d.Switch || d.Reason != "l2_parse_fallback" {
		t.Fatalf("expected l2_parse_fallback for null, got %+v", d)
	}

	// Parent ctx cancel MUST NOT count as failure!
	canceledCtx, cancelFn := stdctx.WithCancel(ctx)
	cancelFn()
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep { return llm.FakeStreamStep{WaitOnCancel: true} }
	mu.Unlock()
	if d, _ := ir.Evaluate(canceledCtx, makeInput(t0, "SECRET_USER_PII_999 取消")); d.Switch || d.Reason != "l2_canceled" {
		t.Fatalf("expected l2_canceled on parent cancel, got %+v", d)
	}

	// Failure 3: provider error containing secret ?key= and Bearer token -> opens circuit!
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Err: errors.New("POST https://generativelanguage.googleapis.com/v1beta?key=AIzaFakeSecret123 failed 401 Authorization: Bearer sk-secret-token-999"),
		}
	}
	mu.Unlock()
	if d, _ := ir.Evaluate(ctx, makeInput(t0, "SECRET_USER_PII_999 触发失败")); d.Switch || d.Reason != "l2_error" {
		t.Fatalf("expected l2_error, got %+v", d)
	}

	// Assert Redis StateCache has the fairy:-prefixed circuit key!
	cbKey := IdleTopicRouterCircuitKey(extModel.ID)
	if !strings.HasPrefix(cbKey, "fairy:idle_topic_router_cb:") {
		t.Fatalf("invalid circuit key prefix: %q", cbKey)
	}
	if raw, ok, err := cache.GetKV(ctx, cbKey); err != nil || !ok || len(raw) == 0 {
		t.Fatalf("expected circuit key %q in StateCache, got ok=%v err=%v", cbKey, ok, err)
	}

	// Call 4 (within 30m cooldown): MUST 0ms skip with l2_circuit_open and 0 LLM calls!
	callsBefore := callCnt.Load()
	dOpen, _ := ir.Evaluate(ctx, makeInput(t0.Add(5*time.Minute), "全新话题"))
	if dOpen.Switch || dOpen.Reason != "l2_circuit_open" || callCnt.Load() != callsBefore {
		t.Fatalf("expected l2_circuit_open with 0 new calls, got dec=%+v callsDelta=%d", dOpen, callCnt.Load()-callsBefore)
	}

	// Assert slog NEVER leaked ?key=, Bearer token, or user PII!
	logs := logBuf.String()
	for _, secret := range []string{"AIzaFakeSecret123", "sk-secret-token-999", "SECRET_USER_PII_999"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("slog leaked sensitive string %q:\n%s", secret, logs)
		}
	}

	// Admin deletes Redis circuit key -> local mirror auto-clears and L2 resumes immediately!
	_ = cache.DeleteKV(ctx, cbKey)
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep {
		return llm.FakeStreamStep{Chunks: []string{`{"related":true}`}}
	}
	mu.Unlock()
	dRecovered, _ := ir.Evaluate(ctx, makeInput(t0.Add(6*time.Minute), "帮我查一下 PostgreSQL 分区表的监控指标"))
	if dRecovered.Switch || dRecovered.Reason != "l2_related" {
		t.Fatalf("expected recovery after cache circuit key deletion, got %+v", dRecovered)
	}

	// Timeout test: WaitOnCancel hits 300ms hard timeout -> l2_timeout & conservative KEEP.
	mu.Lock()
	nextStep = func(_ llm.StreamRequest) llm.FakeStreamStep { return llm.FakeStreamStep{WaitOnCancel: true} }
	mu.Unlock()
	start := time.Now()
	dTimeout, _ := ir.Evaluate(ctx, makeInput(t0.Add(7*time.Minute), "周末去哪玩？"))
	elapsed := time.Since(start)
	if dTimeout.Switch || dTimeout.Reason != "l2_timeout" {
		t.Fatalf("expected l2_timeout conservative keep, got %+v", dTimeout)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected ~300ms timeout, took %v", elapsed)
	}
}

func TestResolveCarryoverSummary_ThreeTierPriorityAndAnchors(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	hist := makeRegularHistory("seg-1", t0, 4)
	hist[len(hist)-2].Content = "<hot_memories>SKIP_ME</hot_memories>\n排查 /var/log/fairy/app.log 里的 PROJ-402 和 ovf_deadbeef1234"
	hist[len(hist)-1].TodoItems = []protocol.TodoItemDTO{
		{ID: "t1", Title: "修复 PG 分区索引", Status: protocol.TodoStatusInProgress},
		{ID: "t2", Title: "已完成任务", Status: protocol.TodoStatusCompleted},
	}
	attMap := map[string][]store.Attachment{
		"u-4": {{ID: "att-1", Filename: "trace.log", ExtractedText: "NEVER_INLINE_DOC_TEXT", SummaryPlaceholder: "[Log: trace.log]"}},
	}

	// Priority 1: PreheatedSummary (+ 1-line deterministic tail when newer regular user msg exists).
	segP1 := &store.TopicSegment{
		ID:                  "seg-1",
		PreheatedSummary:    "Preheated summary of PG work.",
		PreheatedThroughSeq: 6, // hist has user msg at seq 7
		CompactionSummary:   "Older checkpoint compaction summary.",
	}
	s1, src1 := ResolveCarryoverSummary(segP1, hist, attMap, 300)
	if src1 != "preheated" || !strings.Contains(s1, "Preheated summary of PG work.") || !strings.Contains(s1, "Latest user note:") {
		t.Fatalf("unexpected Priority 1 result: src=%q summary=%q", src1, s1)
	}
	if store.EstimateTokens(s1) > 300 {
		t.Fatalf("Priority 1 exceeded 300 tokens: %d", store.EstimateTokens(s1))
	}

	// Priority 2: CompactionSummary when PreheatedSummary is empty.
	segP2 := &store.TopicSegment{
		ID:                "seg-1",
		CompactionSummary: "Checkpoint compaction summary text.",
	}
	s2, src2 := ResolveCarryoverSummary(segP2, hist, attMap, 300)
	if src2 != "checkpoint_compaction" || s2 != "Checkpoint compaction summary text." {
		t.Fatalf("unexpected Priority 2 result: src=%q summary=%q", src2, s2)
	}

	// Priority 3: Deterministic pure-Go fallback preserving identifiers and stripping XML/doc bodies
	// (historical TodoItems are deprecated and must NOT be injected).
	segP3 := &store.TopicSegment{ID: "seg-1"}
	s3, src3 := ResolveCarryoverSummary(segP3, hist, attMap, 300)
	if src3 != "deterministic_fallback" {
		t.Fatalf("expected deterministic_fallback, got %q", src3)
	}
	if strings.Contains(s3, "SKIP_ME") || strings.Contains(s3, "NEVER_INLINE_DOC_TEXT") {
		t.Fatalf("Priority 3 leaked stripped content: %q", s3)
	}
	for _, forbidden := range []string{"修复 PG 分区索引", "已完成任务", "<active_todos>"} {
		if strings.Contains(s3, forbidden) {
			t.Fatalf("Priority 3 must not inject historical todo %q in:\n%s", forbidden, s3)
		}
	}
	for _, want := range []string{"[Log: trace.log]", "PROJ-402", "ovf_deadbeef1234"} {
		if !strings.Contains(s3, want) {
			t.Fatalf("Priority 3 missing anchor %q in:\n%s", want, s3)
		}
	}
	if store.EstimateTokens(s3) > 300 {
		t.Fatalf("Priority 3 exceeded 300 tokens: %d", store.EstimateTokens(s3))
	}
}

func TestIdleTopicRouter_ConcurrencyRace(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, _ = seedRouterModels(t, st, true)
	_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":true,"timeout_ms":300,"circuit_failures":3,"circuit_cooldown_minutes":30}`))

	var counter atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		n := counter.Add(1)
		if n%3 == 0 {
			return llm.FakeStreamStep{Err: errors.New("transient 503")}
		}
		return llm.FakeStreamStep{Chunks: []string{`{"related":false}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	ir := NewIdleTopicRouter(st, router, nil, realtime.NewMemoryStateCache())
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			lastAt := t0.Add(-2 * time.Hour)
			_, _ = ir.Evaluate(ctx, IdleRouteInput{
				UserID:        fmt.Sprintf("user-%d", id%4),
				BotID:         fmt.Sprintf("bot-%d", id%4),
				OpenSegment:   &store.TopicSegment{ID: fmt.Sprintf("seg-%d", id%4), Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &lastAt},
				ActiveHistory: makeRegularHistory(fmt.Sprintf("seg-%d", id%4), t0.Add(-3*time.Hour), 4),
				UserMessage:   store.Message{ID: fmt.Sprintf("u-%d", id), Seq: 9, Content: "全新话题旅游攻略"},
				Now:           t0,
			})
		}(g)
	}
	wg.Wait()
}

func TestV29_P1_1_ParentCtxCancelRaceNeverPollutesCircuitBreaker(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, extModel := seedRouterModels(t, st, true)
	_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":true,"timeout_ms":500,"circuit_failures":3,"circuit_cooldown_minutes":30}`))

	var (
		cancelMu      sync.Mutex
		currentCancel stdctx.CancelFunc
		handlerCalls  atomic.Int32
	)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, idx int) llm.FakeStreamStep {
		handlerCalls.Add(1)
		cancelMu.Lock()
		cancelFn := currentCancel
		cancelMu.Unlock()

		switch idx % 4 {
		case 0:
			// Cancel inside Handler and immediately close empty stream: races select in readLoop & post-readLoop check.
			if cancelFn != nil {
				cancelFn()
			}
			return llm.FakeStreamStep{Chunks: nil}
		case 1:
			// Cancel inside Handler while provider emits chunk error: races readLoop error path + channel drain.
			if cancelFn != nil {
				cancelFn()
			}
			return llm.FakeStreamStep{Err: errors.New("stream aborted on cancel")}
		case 2:
			// Fire cancel asynchronously while readLoop is genuinely blocked in select on WaitOnCancel stream.
			if cancelFn != nil {
				go func() {
					time.Sleep(time.Millisecond)
					cancelFn()
				}()
			}
			return llm.FakeStreamStep{WaitOnCancel: true}
		default:
			// Cancel inside Handler while provider emits a partial chunk and closes: races readLoop delta + post-readLoop check.
			if cancelFn != nil {
				cancelFn()
			}
			return llm.FakeStreamStep{Chunks: []string{`{"related":`}}
		}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	ir := NewIdleTopicRouter(st, router, nil, nil)
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	const (
		totalIters       = 60
		preCanceledIters = 12
	)
	for i := 0; i < totalIters; i++ {
		parentCtx, cancel := stdctx.WithCancel(ctx)
		cancelMu.Lock()
		currentCancel = cancel
		cancelMu.Unlock()
		if i < preCanceledIters {
			// Pre-canceled before Evaluate enters Stream.
			cancel()
		}
		lastAt := t0.Add(-2 * time.Hour)
		dec, _ := ir.Evaluate(parentCtx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &lastAt},
			ActiveHistory: makeRegularHistory("seg-1", t0.Add(-3*time.Hour), 4),
			UserMessage:   store.Message{ID: fmt.Sprintf("u-cancel-%d", i), Seq: 9, Content: "周末去杭州旅游有什么酒店推荐？"},
			Now:           t0,
		})
		cancel()
		if dec.Switch || dec.Reason != "l2_canceled" {
			t.Fatalf("iter %d: expected l2_canceled, got %+v", i, dec)
		}
	}

	if got := handlerCalls.Load(); got != totalIters-preCanceledIters {
		t.Fatalf("expected %d in-flight readLoop cancel races via fp.Handler, got %d", totalIters-preCanceledIters, got)
	}

	// Verify circuit breaker failure count is still strictly 0 and never opened!
	ir.mu.Lock()
	var polluted bool
	var pollutedSnap idleRouterBreakerState
	if stEntry := ir.breakers[extModel.ID]; stEntry != nil && (stEntry.Failures != 0 || !stEntry.OpenUntil.IsZero()) {
		polluted = true
		pollutedSnap = *stEntry
	}
	ir.mu.Unlock()
	if polluted {
		t.Fatalf("parent cancellation polluted circuit breaker state: %+v", pollutedSnap)
	}
}

func TestV29_P2_3_CircuitCooldownExpiryResetsFailureStreak(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, _ = seedRouterModels(t, st, true)
	_, _ = st.SetSetting(ctx, store.SettingKeyIdleTopicRoutingPolicy, json.RawMessage(`{"enabled":true,"timeout_ms":500,"circuit_failures":3,"circuit_cooldown_minutes":30}`))

	var failMode atomic.Bool
	failMode.Store(true)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		if failMode.Load() {
			return llm.FakeStreamStep{Err: errors.New("upstream 503")}
		}
		return llm.FakeStreamStep{Chunks: []string{`{"related":true}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)

	// No Redis StateCache -> exercises in-memory breaker recovery directly.
	ir := NewIdleTopicRouter(st, router, nil, nil)
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	evalAt := func(now time.Time) IdleRouteDecision {
		lastAt := now.Add(-2 * time.Hour)
		dec, _ := ir.Evaluate(ctx, IdleRouteInput{
			UserID:        "user-1",
			BotID:         "bot-1",
			OpenSegment:   &store.TopicSegment{ID: "seg-1", Status: store.TopicSegmentOpen, StartSeq: 1, EndSeq: 8, LastUserInteractionAt: &lastAt},
			ActiveHistory: makeRegularHistory("seg-1", lastAt.Add(-10*time.Minute), 4),
			UserMessage:   store.Message{ID: "u-9", Seq: 9, Content: "周末去杭州旅游有什么酒店推荐？"},
			Now:           now,
		})
		return dec
	}

	// 3 consecutive failures open the circuit breaker.
	for i := 0; i < 3; i++ {
		if d := evalAt(t0.Add(time.Duration(i) * time.Second)); d.Reason != "l2_error" {
			t.Fatalf("fail %d: expected l2_error, got %+v", i+1, d)
		}
	}
	if d := evalAt(t0.Add(5 * time.Minute)); d.Reason != "l2_circuit_open" {
		t.Fatalf("expected l2_circuit_open within cooldown, got %+v", d)
	}

	// Advance past 30m cooldown -> 1 single failure must NOT immediately re-open the breaker!
	tAfterCooldown := t0.Add(31 * time.Minute)
	if d := evalAt(tAfterCooldown); d.Reason != "l2_error" {
		t.Fatalf("first failure after cooldown expected l2_error, got %+v", d)
	}
	failMode.Store(false)
	if d := evalAt(tAfterCooldown.Add(10 * time.Second)); d.Reason != "l2_related" {
		t.Fatalf("single post-cooldown failure must NOT re-open circuit; expected l2_related, got %+v", d)
	}
}

func TestV29_P2_5_DeterministicCarryoverIgnoresScheduledTodos(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	hist := makeRegularHistory("seg-1", t0, 2)
	hist[len(hist)-1].TodoItems = []protocol.TodoItemDTO{
		{ID: "t-user", Title: "完成 PostgreSQL 分区迁移", Status: protocol.TodoStatusInProgress},
	}
	sid := "seg-1"
	hist = append(hist, store.Message{
		ID:                  "sched-todo-msg",
		UserID:              "user-1",
		BotID:               "bot-1",
		Seq:                 99,
		Role:                protocol.MessageRoleAssistant,
		Content:             "Morning scheduled broadcast",
		Status:              protocol.MessageStatusCompleted,
		ParentUserMessageID: nil,
		TopicSegmentID:      &sid,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t-sched", Title: "定时任务内部待办不可泄漏", Status: protocol.TodoStatusPending},
		},
		CreatedAt: t0.Add(30 * time.Minute),
	})

	summary, src := ResolveCarryoverSummary(&store.TopicSegment{ID: "seg-1"}, hist, nil, 300)
	if src != "deterministic_fallback" {
		t.Fatalf("expected deterministic_fallback, got %q", src)
	}
	if strings.Contains(summary, "完成 PostgreSQL 分区迁移") {
		t.Fatalf("historical TodoItems must not be injected into deterministic carryover:\n%s", summary)
	}
	if strings.Contains(summary, "定时任务内部待办不可泄漏") {
		t.Fatalf("scheduled broadcast todo leaked into deterministic carryover:\n%s", summary)
	}
}

func TestV29_P2_6_ShortChatWithHighLastPromptInputTokensProtectedByL0(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	_, _ = seedRouterModels(t, st, true)

	var l2Calls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		l2Calls.Add(1)
		return llm.FakeStreamStep{Chunks: []string{`{"related":false}`}}
	}
	router := llm.NewRouter(st, nil, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	ir := NewIdleTopicRouter(st, router, nil, nil)

	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	lastAt := t0
	sid := "seg-short-chat"
	parentID := "u-hi"
	shortHist := []store.Message{
		{
			ID:             "u-hi",
			UserID:         "user-1",
			BotID:          "bot-1",
			Seq:            1,
			Role:           protocol.MessageRoleUser,
			Content:        "你好",
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &sid,
			TokenCount:     4,
			CreatedAt:      t0.Add(-1 * time.Minute),
		},
		{
			ID:                  "a-hi",
			UserID:              "user-1",
			BotID:               "bot-1",
			Seq:                 2,
			Role:                protocol.MessageRoleAssistant,
			Content:             "你好！有什么可以帮您？",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: &parentID,
			TopicSegmentID:      &sid,
			TokenCount:          12,
			CreatedAt:           t0,
		},
	}

	// LastPromptInputTokens=5000 reflects SystemPrefix + tools[] baseline, NOT conversation volume!
	seg := &store.TopicSegment{
		ID:                    sid,
		Status:                store.TopicSegmentOpen,
		StartSeq:              1,
		EndSeq:                2,
		LastPromptInputTokens: 5000,
		CompactedThroughSeq:   0,
		LastUserInteractionAt: &lastAt,
	}

	dec, _ := ir.Evaluate(ctx, IdleRouteInput{
		UserID:        "user-1",
		BotID:         "bot-1",
		OpenSegment:   seg,
		ActiveHistory: shortHist,
		UserMessage:   store.Message{ID: "u-2", Seq: 3, Content: "周末去杭州旅游有什么酒店推荐？"},
		Now:           t0.Add(40 * time.Minute),
	})
	if dec.Switch || dec.Reason != "l0_below_threshold" {
		t.Fatalf("expected 1-turn short chat with LastPromptInputTokens=5000 protected by L0, got %+v", dec)
	}
	if l2Calls.Load() != 0 {
		t.Fatalf("expected 0 L2 calls, got %d", l2Calls.Load())
	}
	if dec.ActiveEstTokens >= 2000 {
		t.Fatalf("expected ActiveEstTokens to exclude SystemPrefix baseline, got %d", dec.ActiveEstTokens)
	}
}
