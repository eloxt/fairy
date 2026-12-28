package context

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func setupV29AssemblerEnv(t *testing.T, fp *llm.FakeProvider, configureExtract bool) (*store.MemoryStore, *Assembler, store.Bot, store.Model, store.Model) {
	t.Helper()
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	if fp == nil {
		fp = llm.NewFakeProvider()
	}
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	mainModel, extractModel := seedRouterModels(t, st, configureExtract)
	bot, err := st.CreateBot(ctx, store.Bot{
		ID:                "bot-v29",
		UserID:            "user-v29",
		Name:              "Fairy",
		SystemPrompt:      "You are Fairy.",
		ModelID:           &mainModel.ID,
		AutoMemoryEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	memSvc := memory.NewService(st, bus, router)
	asm := NewAssembler(st, memSvc, router)
	asm.SetUsageService(usageSvc)
	asm.SetStateCache(cache)
	return st, asm, bot, mainModel, extractModel
}

func TestV29_Assembler_IdleSoftSwitch_15TurnKVCacheStability_AndCrossSegmentRecall(t *testing.T) {
	ctx := stdctx.Background()
	var l2Calls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ stdctx.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if strings.Contains(req.SystemPrefix, "topic-continuity classifier") {
			l2Calls.Add(1)
			return llm.FakeStreamStep{
				Chunks: []string{`{"related":false}`},
				Usage:  llm.TokenUsage{InputTokens: 180, OutputTokens: 6},
			}
		}
		// Query rewriter or anything else: return empty/pass-through
		return llm.FakeStreamStep{Chunks: []string{`{"subqueries":[]}`}}
	}

	st, asm, bot, mainModel, _ := setupV29AssemblerEnv(t, fp, true)
	t0 := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

	// Seed 1 procedural memory so we also verify procedural_snapshot re-anchoring on idle switch.
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID:         "mem-proc-1",
		UserID:     bot.UserID,
		Tier:       protocol.MemoryTierHot,
		Status:     protocol.MemoryStatusActive,
		Content:    "回复优先给结论再列要点",
		MemoryKind: store.MemoryKindProcedural,
		Source:     protocol.MemorySourceManual,
		CreatedAt:  t0,
		UpdatedAt:  t0,
	})

	// Seed 4 regular turns in initial open segment discussing "星火项目 PostgreSQL 分区方案".
	var seq int64
	var oldSegID string
	for i := 1; i <= 4; i++ {
		seq++
		ts := t0.Add(time.Duration(i*2) * time.Minute)
		var segPtr *string
		if oldSegID != "" {
			s := oldSegID
			segPtr = &s
		}
		uMsg, err := st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("old-u-%d", i),
			UserID:         bot.UserID,
			BotID:          bot.ID,
			Seq:            seq,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("星火项目 PostgreSQL 按月分区方案第 %d 轮讨论，表名 events_2026", i),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: segPtr,
			CreatedAt:      ts,
		})
		if err != nil {
			t.Fatalf("CreateMessage old user %d: %v", i, err)
		}
		out, err := asm.Assemble(ctx, AssembleInput{
			UserID:      bot.UserID,
			Bot:         bot,
			Model:       mainModel,
			UserMessage: uMsg,
			Timezone:    "UTC",
			Now:         ts,
		})
		if err != nil {
			t.Fatalf("Assemble old turn %d: %v", i, err)
		}
		if out.TopicSwitched {
			t.Fatalf("unexpected switch on continuous turn %d", i)
		}
		if oldSegID == "" {
			oldSegID = out.SegmentID
		}
		uMsg.TopicSegmentID = &oldSegID
		_, _ = st.UpdateMessage(ctx, uMsg)

		seq++
		parentID := uMsg.ID
		_, err = st.CreateMessage(ctx, store.Message{
			ID:                  fmt.Sprintf("old-a-%d", i),
			UserID:              bot.UserID,
			BotID:               bot.ID,
			Seq:                 seq,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("星火项目分区方案确认 %d：按 created_at 按月分区，保留 12 个月热数据。", i),
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: &parentID,
			TopicSegmentID:      &oldSegID,
			CreatedAt:           ts.Add(15 * time.Second),
		})
		if err != nil {
			t.Fatalf("CreateMessage old assistant %d: %v", i, err)
		}
	}

	// Simulate background topic_preheat having written a preheated summary during the quiet period.
	preheatAt := t0.Add(20 * time.Minute)
	updated, err := st.UpdateTopicSegmentPreheat(ctx, bot.UserID, bot.ID, oldSegID, "前情：讨论了星火项目 PostgreSQL events_2026 按月分区方案，保留 12 个月热数据。", seq, preheatAt)
	if err != nil || !updated {
		t.Fatalf("UpdateTopicSegmentPreheat: updated=%v err=%v", updated, err)
	}

	// --- Idle 2 hours -> New unrelated topic triggers atomic soft switch! ---
	switchTime := t0.Add(2*time.Hour + 15*time.Minute)
	seq++
	uNew1, err := st.CreateMessage(ctx, store.Message{
		ID:        "new-u-1",
		UserID:    bot.UserID,
		BotID:     bot.ID,
		Seq:       seq,
		Role:      protocol.MessageRoleUser,
		Content:   "周末想去杭州旅游两天，推荐一下西湖附近路线",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: switchTime,
	})
	if err != nil {
		t.Fatalf("CreateMessage new-u-1: %v", err)
	}
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID:      bot.UserID,
		Bot:         bot,
		Model:       mainModel,
		UserMessage: uNew1,
		Timezone:    "UTC",
		Now:         switchTime,
	})
	if err != nil {
		t.Fatalf("Assemble switch turn: %v", err)
	}

	if !out1.TopicSwitched {
		t.Fatalf("expected TopicSwitched == true after 2h idle + unrelated topic")
	}
	if out1.ReanchorReason != "idle_topic_switch" {
		t.Fatalf("expected ReanchorReason == idle_topic_switch, got %q", out1.ReanchorReason)
	}
	if out1.SegmentID == "" || out1.SegmentID == oldSegID {
		t.Fatalf("expected new segment ID distinct from %q, got %q", oldSegID, out1.SegmentID)
	}
	if l2Calls.Load() != 1 {
		t.Fatalf("expected 1 L2 call, got %d", l2Calls.Load())
	}

	// Verify old segment is closed with EndSeq < uNew1.Seq and EndedAt set.
	closedOld, err := st.GetTopicSegmentByID(ctx, bot.UserID, oldSegID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID old: %v", err)
	}
	if closedOld.Status != store.TopicSegmentClosed || closedOld.EndSeq >= uNew1.Seq || closedOld.EndedAt == nil {
		t.Fatalf("old segment not cleanly closed: %+v (uNew1.Seq=%d)", closedOld, uNew1.Seq)
	}

	// Verify new segment metadata & carryover summary.
	newSeg, err := st.GetTopicSegmentByID(ctx, bot.UserID, out1.SegmentID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID new: %v", err)
	}
	if newSeg.StartSeq != uNew1.Seq || !strings.Contains(newSeg.CarryoverSummary, "星火项目 PostgreSQL") {
		t.Fatalf("unexpected new segment state: %+v", newSeg)
	}
	var metaMap map[string]any
	if err := json.Unmarshal(newSeg.RoutingMeta, &metaMap); err != nil || metaMap["summary_source"] != "preheated" || metaMap["prev_segment_id"] != oldSegID {
		t.Fatalf("unexpected routing_meta: %s (err=%v)", string(newSeg.RoutingMeta), err)
	}

	// Verify topic_compact job was enqueued for closedOld.
	jobs, _ := st.ListJobs(ctx, store.JobStatusPending)
	foundCompact := false
	for _, j := range jobs {
		if j.Kind == store.JobKindTopicCompact && j.DedupeKey == "topic_compact:"+oldSegID {
			foundCompact = true
		}
	}
	if !foundCompact {
		t.Fatalf("expected pending topic_compact:%s job, got %+v", oldSegID, jobs)
	}

	// Verify Epoch Turn 1 message list has ONLY 1 message (no old raw history) and carries <prev_topic_summary> in U_1 (NOT SystemPrefix).
	if len(out1.Messages) != 1 {
		t.Fatalf("expected 1 message on new Epoch Turn 1, got %d", len(out1.Messages))
	}
	if strings.Contains(out1.SystemPrefix, "<prev_topic_summary>") {
		t.Fatalf("SystemPrefix must NEVER contain <prev_topic_summary>")
	}
	u1Text := out1.Messages[0].CombinedText()
	if !strings.Contains(u1Text, "<prev_topic_summary>") || !strings.Contains(u1Text, "星火项目 PostgreSQL") {
		t.Fatalf("expected <prev_topic_summary> with preheated summary in Turn 1 user message:\n%s", u1Text)
	}

	// Persist Turn 1 assistant reply.
	seq++
	p1 := uNew1.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:                  "new-a-1",
		UserID:              bot.UserID,
		BotID:               bot.ID,
		Seq:                 seq,
		Role:                protocol.MessageRoleAssistant,
		Content:             "建议第一天西湖环湖，第二天灵隐寺+龙井村。",
		Status:              protocol.MessageStatusCompleted,
		ParentUserMessageID: &p1,
		TopicSegmentID:      &out1.SegmentID,
		CreatedAt:           switchTime.Add(15 * time.Second),
	})

	// --- Simulate async topic_compact updating closedOld.Summary AFTER Turn 1! ---
	// This previously caused KV Cache drift / duplicate <prev_topic_summary> on Turn 2.
	closedOld.Summary = "ASYNC_OFFICIAL_SUMMARY_星火项目_PostgreSQL_按月分区方案_events_2026"
	closedOld.SearchTokens = "星火 项目 postgresql 按月 分区 方案 events_2026"
	if _, err := st.UpdateTopicSegment(ctx, closedOld); err != nil {
		t.Fatalf("UpdateTopicSegment async compact: %v", err)
	}

	// --- Run Turns 2..15 in new Epoch and verify 100% KV Cache Prefix Byte-Identity + zero duplicate <prev_topic_summary> ---
	pinnedSysPrefix := out1.SystemPrefix
	prevMsgs := out1.Messages

	for turn := 2; turn <= 15; turn++ {
		seq++
		turnTime := switchTime.Add(time.Duration(turn*2) * time.Minute)
		prompt := fmt.Sprintf("杭州行程第 %d 个问题：推荐附近小吃", turn)
		if turn == 3 {
			// Turn 3 tests V2.8 cross-segment recall ("no true amnesia")!
			prompt = "对了，之前聊的星火项目 PostgreSQL 按月分区方案当时怎么定的？"
		}
		uMsg, err := st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("new-u-%d", turn),
			UserID:         bot.UserID,
			BotID:          bot.ID,
			Seq:            seq,
			Role:           protocol.MessageRoleUser,
			Content:        prompt,
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &out1.SegmentID,
			CreatedAt:      turnTime,
		})
		if err != nil {
			t.Fatalf("CreateMessage new-u-%d: %v", turn, err)
		}
		out, err := asm.Assemble(ctx, AssembleInput{
			UserID:      bot.UserID,
			Bot:         bot,
			Model:       mainModel,
			UserMessage: uMsg,
			Timezone:    "UTC",
			Now:         turnTime,
		})
		if err != nil {
			t.Fatalf("Assemble new turn %d: %v", turn, err)
		}
		if out.TopicSwitched {
			t.Fatalf("unexpected topic switch on Turn %d", turn)
		}
		if out.SystemPrefix != pinnedSysPrefix {
			t.Fatalf("KV Cache bust! SystemPrefix drifted on Turn %d", turn)
		}
		// Verify EVERY prior message is 100% byte-identical prefix!
		for idx := 0; idx < len(prevMsgs); idx++ {
			if out.Messages[idx].Role != prevMsgs[idx].Role || out.Messages[idx].CombinedText() != prevMsgs[idx].CombinedText() {
				t.Fatalf("KV Cache prefix drift on Turn %d at message index %d!\nprev=%q\ncurr=%q",
					turn, idx, prevMsgs[idx].CombinedText(), out.Messages[idx].CombinedText())
			}
		}
		// Verify Turn 2..15 NEVER emit a second <prev_topic_summary>!
		currText := out.Messages[len(out.Messages)-1].CombinedText()
		if strings.Contains(currText, "<prev_topic_summary>") {
			t.Fatalf("Turn %d re-emitted <prev_topic_summary> after async topic_compact:\n%s", turn, currText)
		}

		// Turn 3: Verify V2.8 cross-segment recall retrieved old segment into <retrieved_context>!
		if turn == 3 {
			if !strings.Contains(currText, "<retrieved_context") || !strings.Contains(currText, "ASYNC_OFFICIAL_SUMMARY_星火项目_PostgreSQL") {
				t.Fatalf("Turn 3 expected V2.8 cross-segment recall of old closed segment, got:\n%s", currText)
			}
		}

		prevMsgs = out.Messages
		seq++
		parentID := uMsg.ID
		_, _ = st.CreateMessage(ctx, store.Message{
			ID:                  fmt.Sprintf("new-a-%d", turn),
			UserID:              bot.UserID,
			BotID:               bot.ID,
			Seq:                 seq,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("行程回复 %d", turn),
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: &parentID,
			TopicSegmentID:      &out1.SegmentID,
			CreatedAt:           turnTime.Add(10 * time.Second),
		})
	}

	if l2Calls.Load() != 1 {
		t.Fatalf("expected zero additional L2 calls during continuous Turns 2..15, total=%d", l2Calls.Load())
	}
}

func TestV29_Assembler_UnattendedNeverSplitsOrResetsIdleClock(t *testing.T) {
	ctx := stdctx.Background()
	st, asm, bot, mainModel, _ := setupV29AssemblerEnv(t, nil, false)
	t0 := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)

	// Seed an open segment with 4 turns and LastUserInteractionAt = 20:00.
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                    "seg-sched-iso",
		UserID:                bot.UserID,
		BotID:                 bot.ID,
		StartSeq:              1,
		EndSeq:                8,
		LastUserInteractionAt: &t0,
		Status:                store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	for _, m := range makeRegularHistory(seg.ID, t0.Add(-10*time.Minute), 4) {
		m.UserID = bot.UserID
		m.BotID = bot.ID
		_, _ = st.CreateMessage(ctx, m)
	}

	// 48h later, an unattended SendScheduledMessage arrives -> MUST NOT split AND MUST NOT update LastUserInteractionAt!
	schedTime := t0.Add(48 * time.Hour)
	uSched, _ := st.CreateMessage(ctx, store.Message{
		ID:        "u-sched-send",
		UserID:    bot.UserID,
		BotID:     bot.ID,
		Seq:       9,
		Role:      protocol.MessageRoleUser,
		Content:   "定时发送：汇报今日天气",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: schedTime,
	})
	outSched, err := asm.Assemble(ctx, AssembleInput{
		UserID:      bot.UserID,
		Bot:         bot,
		Model:       mainModel,
		UserMessage: uSched,
		Unattended:  true,
		Now:         schedTime,
	})
	if err != nil {
		t.Fatalf("Assemble unattended: %v", err)
	}
	if outSched.TopicSwitched || outSched.SegmentID != seg.ID {
		t.Fatalf("unattended turn must not switch segment: switched=%v seg=%q", outSched.TopicSwitched, outSched.SegmentID)
	}

	reloadedSeg, _ := st.GetTopicSegmentByID(ctx, bot.UserID, seg.ID)
	if reloadedSeg.LastUserInteractionAt == nil || !reloadedSeg.LastUserInteractionAt.Equal(t0) {
		t.Fatalf("unattended turn polluted LastUserInteractionAt: got %v, want %v", reloadedSeg.LastUserInteractionAt, t0)
	}

	// 1 hour later, an interactive user message arrives -> since LastUserInteractionAt is STILL t0 (49h ago), P5 switches!
	userTime := schedTime.Add(1 * time.Hour)
	uInteractive, _ := st.CreateMessage(ctx, store.Message{
		ID:        "u-interactive",
		UserID:    bot.UserID,
		BotID:     bot.ID,
		Seq:       10,
		Role:      protocol.MessageRoleUser,
		Content:   "帮我推荐几本科幻小说",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: userTime,
	})
	outUser, err := asm.Assemble(ctx, AssembleInput{
		UserID:      bot.UserID,
		Bot:         bot,
		Model:       mainModel,
		UserMessage: uInteractive,
		Unattended:  false,
		Now:         userTime,
	})
	if err != nil {
		t.Fatalf("Assemble interactive: %v", err)
	}
	if !outUser.TopicSwitched || outUser.ReanchorReason != "idle_topic_switch" {
		t.Fatalf("expected P5 idle switch after preserved 49h idle clock, got switched=%v reason=%q", outUser.TopicSwitched, outUser.ReanchorReason)
	}
}
