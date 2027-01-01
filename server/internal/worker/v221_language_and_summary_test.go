package worker

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func containsCJKWorker(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestV221_AC11_MemoryExtractLanguageLock_ChineseMixedFallbackAndEnglish(t *testing.T) {
	ctx := context.Background()

	// Static check: memoryExtractSystemPromptV28 must be pure English (0 CJK) and contain the language preservation rule.
	if containsCJKWorker(memoryExtractSystemPromptV28) {
		t.Fatalf("memoryExtractSystemPromptV28 must contain 0 CJK characters")
	}
	if !strings.Contains(memoryExtractSystemPromptV28, "in the same natural language the user uses") {
		t.Fatalf("memoryExtractSystemPromptV28 missing explicit language preservation rule")
	}

	runExtractCase := func(t *testing.T, existingMem string, userMsg string) (capturedSys string, capturedUser string) {
		t.Helper()
		st := store.NewMemoryStore()
		u, err := st.CreateUser(ctx, store.User{Email: "ext-lang@test.local", PasswordHash: "x"})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		mod, err := st.CreateModel(ctx, store.Model{
			ID:              "m-ext-v221",
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4",
			DisplayName:     "ExtractModel",
			ContextWindow:   64000,
			MaxOutputTokens: 2048,
			IsEnabled:       true,
			IsDefault:       true,
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		bot, err := st.CreateBot(ctx, store.Bot{UserID: u.ID, Name: "Fairy", ModelID: &mod.ID})
		if err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		if existingMem != "" {
			_, err := st.CreateMemory(ctx, store.Memory{
				UserID:     u.ID,
				Tier:       protocol.MemoryTierHot,
				Status:     protocol.MemoryStatusActive,
				MemoryKind: store.MemoryKindSemantic,
				Source:     protocol.MemorySourceAuto,
				Content:    existingMem,
			})
			if err != nil {
				t.Fatalf("CreateMemory: %v", err)
			}
		}
		uMsg, err := st.CreateMessage(ctx, store.Message{
			UserID:  u.ID,
			BotID:   bot.ID,
			Role:    protocol.MessageRoleUser,
			Content: userMsg,
			Status:  protocol.MessageStatusCompleted,
		})
		if err != nil {
			t.Fatalf("CreateMessage user: %v", err)
		}
		parentID := uMsg.ID
		_, _ = st.CreateMessage(ctx, store.Message{
			UserID:              u.ID,
			BotID:               bot.ID,
			Role:                protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID,
			Content:             "Noted.",
			Status:              protocol.MessageStatusCompleted,
		})

		var mu sync.Mutex
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			mu.Lock()
			capturedSys = req.SystemPrefix
			if len(req.Messages) > 0 {
				capturedUser = req.Messages[0].Content
			}
			mu.Unlock()
			return llm.FakeStreamStep{
				Chunks: []string{`{"operations":[]}`},
				Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 10},
			}
		}

		usageSvc := usage.NewService(st)
		router := llm.NewRouter(st, usageSvc, nil)
		router.RegisterProvider(protocol.ProviderAnthropic, fp)
		router.SetEmbedder(llm.NewFakeEmbedder(8))
		memSvc := memory.NewService(st, nil, router)

		w := New(st, router, memSvc, usageSvc, nil)
		payload, _ := json.Marshal(map[string]any{
			"user_id": u.ID,
			"bot_id":  bot.ID,
		})
		if err := w.handleMemoryExtract(ctx, store.BGJob{ID: "job-ext-lang", Payload: payload}, time.Now().UTC()); err != nil {
			t.Fatalf("handleMemoryExtract: %v", err)
		}
		return capturedSys, capturedUser
	}

	// 1. Chinese with heavy file paths, URLs, and Go fenced code -> still locks to Chinese.
	_, cnMixedUser := runExtractCase(
		t,
		"",
		"请记住我的配置目录在 ~/Library/Application Support/Fairy/config.json，后端必须用 PostgreSQL 和 Go：\n```go\nconst BuildFlags = \"CGO_ENABLED=0 GOOS=linux GOARCH=amd64\"\n```\n以后构建都遵循这个约束。",
	)
	if !strings.Contains(cnMixedUser, "LANGUAGE: The user writes in Chinese.") {
		t.Fatalf("expected Chinese LANGUAGE directive for mixed CN+code message, got:\n%s", cnMixedUser)
	}

	// 2. Code-only user turn with existing Chinese memories -> falls back to existing memories majority language (Chinese).
	_, fallbackUser := runExtractCase(
		t,
		"用户目前在上海从事服务端研发工作",
		"```bash\nCGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./server/cmd/fairy-server\n```",
	)
	if !strings.Contains(fallbackUser, "LANGUAGE: The user writes in Chinese.") {
		t.Fatalf("expected fallback to Chinese LANGUAGE directive from existing memories, got:\n%s", fallbackUser)
	}

	// 3. Pure English turn with no CJK memories -> omits CJK LANGUAGE directive.
	_, enUser := runExtractCase(
		t,
		"User prefers dark mode and concise bullet answers.",
		"Please remember that I am traveling to Berlin next Tuesday for a conference.",
	)
	if strings.Contains(enUser, "LANGUAGE: The user writes in") {
		t.Fatalf("did not expect CJK LANGUAGE directive for English turn, got:\n%s", enUser)
	}
}

func TestV221_AC05_AC06_TopicPreheatAndCompactShareAdaptivePromptAndSanitizePointers(t *testing.T) {
	ctx := context.Background()

	// Single source of truth: topicPreheatSystemPrompt MUST equal chatctx.AdaptiveTopicBriefSystemPrompt and have 0 CJK.
	if topicPreheatSystemPrompt != chatctx.AdaptiveTopicBriefSystemPrompt {
		t.Fatalf("topicPreheatSystemPrompt must alias chatctx.AdaptiveTopicBriefSystemPrompt")
	}
	if containsCJKWorker(chatctx.AdaptiveTopicBriefSystemPrompt) {
		t.Fatalf("AdaptiveTopicBriefSystemPrompt must contain 0 CJK characters")
	}
	for _, hdr := range []string{chatctx.SectionHeaderRecap, chatctx.SectionHeaderDecisions, chatctx.SectionHeaderPending, chatctx.SectionHeaderEntities} {
		if !strings.Contains(chatctx.CheckpointCompactionSystemPrompt, hdr) {
			t.Fatalf("CheckpointCompactionSystemPrompt missing English section header %q", hdr)
		}
	}

	st := store.NewMemoryStore()
	u, _ := st.CreateUser(ctx, store.User{Email: "v221-brief@test.local", PasswordHash: "x"})
	mod, _ := st.CreateModel(ctx, store.Model{
		ID:              "m-brief-v221",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "BriefModel",
		ContextWindow:   64000,
		MaxOutputTokens: 2048,
		IsEnabled:       true,
		IsDefault:       true,
	})
	_, _ = st.SetSetting(ctx, store.SettingKeyExtractModelID, json.RawMessage(`"m-brief-v221"`))
	bot, _ := st.CreateBot(ctx, store.Bot{UserID: u.ID, Name: "Fairy", ModelID: &mod.ID})

	t0 := time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC)
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:                u.ID,
		BotID:                 bot.ID,
		StartSeq:              1,
		EndSeq:                8,
		Status:                store.TopicSegmentOpen,
		LastUserInteractionAt: &t0,
	})
	u1, _ := st.CreateMessage(ctx, store.Message{
		UserID:         u.ID,
		BotID:          bot.ID,
		TopicSegmentID: &seg.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "今天加班好累，刚点了一杯热拿铁放松一下。",
		Status:         protocol.MessageStatusCompleted,
		CreatedAt:      t0,
	})
	p1 := u1.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		UserID:              u.ID,
		BotID:               bot.ID,
		TopicSegmentID:      &seg.ID,
		Role:                protocol.MessageRoleAssistant,
		ParentUserMessageID: &p1,
		Content:             "辛苦了！喝杯热拿铁好好歇一会儿。",
		Status:              protocol.MessageStatusCompleted,
		CreatedAt:           t0.Add(20 * time.Second),
	})
	for i := 2; i <= 4; i++ {
		uN, _ := st.CreateMessage(ctx, store.Message{
			UserID:         u.ID,
			BotID:          bot.ID,
			TopicSegmentID: &seg.ID,
			Role:           protocol.MessageRoleUser,
			Content:        "周末打算去公园晒太阳，顺便听点轻音乐放松。",
			Status:         protocol.MessageStatusCompleted,
			CreatedAt:      t0.Add(time.Duration(i*30) * time.Second),
		})
		pN := uN.ID
		_, _ = st.CreateMessage(ctx, store.Message{
			UserID:              u.ID,
			BotID:               bot.ID,
			TopicSegmentID:      &seg.ID,
			Role:                protocol.MessageRoleAssistant,
			ParentUserMessageID: &pN,
			Content:             "听起来太惬意了，好好放松一下！",
			Status:              protocol.MessageStatusCompleted,
			CreatedAt:           t0.Add(time.Duration(i*30+15) * time.Second),
		})
	}

	var mu sync.Mutex
	var capturedPrompts []string
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		capturedPrompts = append(capturedPrompts, req.SystemPrefix)
		mu.Unlock()
		// Return natural brief with one real pointer + one fabricated UUID to test deterministic pointer stripping.
		fakeSummary := "The user vented about working late and unwinding with a hot latte; the assistant offered warm encouragement.\nRefs: [msg:" + u1.ID + " | 2026-06-20 18:00], [msg:99999999-9999-4999-8999-999999999999 | 2026-06-20 18:01]"
		return llm.FakeStreamStep{
			Chunks: []string{fakeSummary},
			Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 35},
		}
	}

	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	w := New(st, router, nil, usageSvc, nil)

	// 1. Run handleTopicPreheat after idle threshold.
	payload, _ := json.Marshal(map[string]string{
		"user_id":    u.ID,
		"bot_id":     bot.ID,
		"segment_id": seg.ID,
	})
	if err := w.handleTopicPreheat(ctx, store.BGJob{ID: "job-preheat-v221", Payload: payload}, t0.Add(30*time.Minute)); err != nil {
		t.Fatalf("handleTopicPreheat: %v", err)
	}
	segAfterPreheat, err := st.GetTopicSegmentByID(ctx, u.ID, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID after preheat: %v", err)
	}
	if !strings.Contains(segAfterPreheat.PreheatedSummary, u1.ID) {
		t.Fatalf("expected real message pointer preserved in preheated summary:\n%s", segAfterPreheat.PreheatedSummary)
	}
	if strings.Contains(segAfterPreheat.PreheatedSummary, "99999999-9999-4999-8999-999999999999") {
		t.Fatalf("hallucinated pointer UUID leaked into preheated summary:\n%s", segAfterPreheat.PreheatedSummary)
	}
	for _, forbidden := range []string{"目标：", "结论：", "待办：", "关键指针：", "Open:"} {
		if strings.Contains(segAfterPreheat.PreheatedSummary, forbidden) {
			t.Fatalf("casual preheated summary must not contain %q:\n%s", forbidden, segAfterPreheat.PreheatedSummary)
		}
	}

	// 2. Run handleTopicCompact on a second closed task segment (with no preheated summary) to verify
	// identical shared AdaptiveTopicBriefSystemPrompt + hallucinated pointer stripping on the compact path.
	seg2, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:   u.ID,
		BotID:    bot.ID,
		StartSeq: 9,
		EndSeq:   10,
		Status:   store.TopicSegmentClosed,
	})
	uTask, _ := st.CreateMessage(ctx, store.Message{
		UserID:         u.ID,
		BotID:          bot.ID,
		TopicSegmentID: &seg2.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "帮我跟进 PostgreSQL 连接池配置。",
		Status:         protocol.MessageStatusCompleted,
		CreatedAt:      t0.Add(20 * time.Minute),
	})
	pTask := uTask.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		UserID:              u.ID,
		BotID:               bot.ID,
		TopicSegmentID:      &seg2.ID,
		Role:                protocol.MessageRoleAssistant,
		ParentUserMessageID: &pTask,
		Content:             "好的，先记录待办。",
		TodoItems: []protocol.TodoItemDTO{
			{ID: "td-open", Title: "核对连接池最大连接数", Status: protocol.TodoStatusInProgress},
		},
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: t0.Add(21 * time.Minute),
	})
	payload2, _ := json.Marshal(map[string]string{
		"user_id":    u.ID,
		"bot_id":     bot.ID,
		"segment_id": seg2.ID,
	})
	if err := w.handleTopicCompact(ctx, store.BGJob{ID: "job-compact-v221", Payload: payload2}, t0.Add(35*time.Minute)); err != nil {
		t.Fatalf("handleTopicCompact: %v", err)
	}
	segAfterCompact, err := st.GetTopicSegmentByID(ctx, u.ID, seg2.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID after compact: %v", err)
	}
	if strings.Contains(segAfterCompact.Summary, "99999999-9999-4999-8999-999999999999") {
		t.Fatalf("hallucinated pointer UUID leaked into compacted summary:\n%s", segAfterCompact.Summary)
	}
	if strings.Contains(segAfterCompact.Summary, "核对连接池最大连接数") || strings.Contains(segAfterCompact.Summary, "<active_todos>") {
		t.Fatalf("historical TodoItems must not be injected into compacted task summary:\n%s", segAfterCompact.Summary)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(capturedPrompts) != 2 {
		t.Fatalf("expected 2 LLM calls (preheat + compact), got %d", len(capturedPrompts))
	}
	if capturedPrompts[0] != chatctx.AdaptiveTopicBriefSystemPrompt {
		t.Fatalf("topic_preheat must use exact chatctx.AdaptiveTopicBriefSystemPrompt, got:\n%s", capturedPrompts[0])
	}
	if !strings.HasPrefix(capturedPrompts[1], chatctx.AdaptiveTopicBriefSystemPrompt) || !strings.Contains(capturedPrompts[1], "key_entities") {
		t.Fatalf("topic_compact must derive directly from chatctx.AdaptiveTopicBriefSystemPrompt with JSON envelope, got:\n%s", capturedPrompts[1])
	}
}
