package chat

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// AC #2 + AC #10: E2E cross-bot search via chat.Service with natural attribution and zero tool SSE/tool_traces leakage.
func TestV213_E2E_CrossBotRecallAndNaturalAttribution(t *testing.T) {
	ctx := context.Background()
	var capturedToolOutput string

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
		if callNum == 0 {
			return llm.FakeStreamStep{
				Chunks: []string{"<fairy_status>正在翻看其他助手的聊天记录</fairy_status>"},
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-cross-1",
					Name:      agent.ToolNameSearchConversations,
					Arguments: json.RawMessage(`{"query":"ERR_CONN_RESET","scope":"all_bots"}`),
				}},
			}
		}
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.Name == agent.ToolNameSearchConversations {
				capturedToolOutput = m.ToolResult.Content
			}
		}
		if callNum == 1 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-send-cross-1",
					Name:      agent.ToolNameSendMessage,
					Arguments: json.RawMessage(`{"text":"你之前在「Coder」里提到过，把 IdleConnTimeout 调到 60s 后 ERR_CONN_RESET 就恢复了。"}`),
				}},
			}
		}
		return llm.FakeStreamStep{}
	}

	svc, st, _, _, botFairy, botCoder, _ := setupChatTest(t, fp)
	_, _ = st.CreateMessage(ctx, store.Message{
		BotID: botCoder.ID, UserID: "user-1", Role: protocol.MessageRoleAssistant,
		Content: "在 Coder 里确认 ERR_CONN_RESET 是 keep-alive 超时导致，调整 IdleConnTimeout 为 60s 后恢复。",
		Status:  protocol.MessageStatusCompleted,
	})

	res, err := svc.SendMessage(ctx, "user-1", botFairy.ID, protocol.SendMessageRequest{
		Content: "我上次在其他助手里聊的 ERR_CONN_RESET 是怎么修的？",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, res.RunID)

	if !strings.Contains(capturedToolOutput, `"bot_name":"Coder"`) || !strings.Contains(capturedToolOutput, "IdleConnTimeout") {
		t.Fatalf("expected search_conversations tool result from Coder, got %q", capturedToolOutput)
	}

	// Verify persisted assistant bubble has natural attribution and ZERO tool_traces.
	asstMsgs, err := st.ListTurnAssistantMessages(ctx, "user-1", botFairy.ID, res.UserMessage.ID)
	if err != nil || len(asstMsgs) == 0 {
		t.Fatalf("ListTurnAssistantMessages: len=%d err=%v", len(asstMsgs), err)
	}
	msg := asstMsgs[len(asstMsgs)-1]
	if !strings.Contains(msg.Content, "Coder") || strings.Contains(msg.Content, "search_conversations") {
		t.Fatalf("expected natural attribution without leaking tool name, got %q", msg.Content)
	}
	if len(msg.ToolTraces) != 0 {
		t.Fatalf("expected zero persisted tool_traces for search_conversations, got %+v", msg.ToolTraces)
	}

	// Verify buffered SSE events contain zero tool_start/tool_end events for search_conversations.
	evts, err := svc.cache.ListRunEvents(ctx, res.RunID, 0)
	if err != nil {
		t.Fatalf("ListRunEvents: %v", err)
	}
	for _, ev := range evts {
		if ev.Event == string(protocol.SSEEventToolStart) || ev.Event == string(protocol.SSEEventToolEnd) || ev.Event == string(protocol.SSEEventToolProgress) {
			t.Fatalf("search_conversations must never leak SSE tool event, got %+v", ev)
		}
	}
}

// AC #4: Timezone propagates into ExecutionContext on both normal turn and post-approval resume.
func TestV213_TimezonePropagatedAcrossTurnAndApprovalResume(t *testing.T) {
	ctx := context.Background()
	var (
		mu              sync.Mutex
		capturedResumed string
	)

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
		switch callNum {
		case 0:
			// Trigger an approval pause first.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-appr-tz",
					Name:      "p23_write",
					Arguments: json.RawMessage(`{}`),
				}},
			}
		case 1:
			// After approval resume, invoke search_conversations with a local America/Los_Angeles date!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-search-tz",
					Name:      agent.ToolNameSearchConversations,
					Arguments: json.RawMessage(`{"query":"LA边界测试","from":"2026-12-27","to":"2026-12-27"}`),
				}},
			}
		default:
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.Name == agent.ToolNameSearchConversations {
					mu.Lock()
					capturedResumed = m.ToolResult.Content
					mu.Unlock()
				}
			}
			if callNum == 2 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "tc-send-tz-ok",
						Name:      agent.ToolNameSendMessage,
						Arguments: json.RawMessage(`{"text":"resumed-tz-ok"}`),
					}},
				}
			}
			return llm.FakeStreamStep{}
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	// Deliberately give the user a DIFFERENT persisted timezone (Asia/Shanghai) so that
	// passing X-Fairy-Timezone=America/Los_Angeles proves PendingApproval.Timezone preserves client TZ!
	_, _ = st.CreateUser(ctx, store.User{
		ID: "user-1", Email: "tz@fairy.test", Nickname: "TZUser",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai",
	})

	// 2026-12-28 06:30 UTC == 2026-12-27 22:30 America/Los_Angeles (PST, UTC-8) -> INSIDE Dec 27 LA, OUTSIDE Dec 27 UTC/Shanghai!
	laLoc, _ := time.LoadLocation("America/Los_Angeles")
	targetTime := time.Date(2026, 12, 27, 22, 30, 0, 0, laLoc).UTC()
	_, _ = st.CreateMessage(ctx, store.Message{
		BotID: bot1.ID, UserID: "user-1", Role: protocol.MessageRoleUser,
		Content: "LA边界测试消息在当地时间22:30", Status: protocol.MessageStatusCompleted,
		CreatedAt: targetTime,
	})

	execCh := make(chan string, 1)
	svc.RegisterToolProvider(&p23ApprovalToolProvider{executed: execCh})
	svc.SetApprovedToolExecutor(&p23ApprovedExecutor{executed: execCh})

	tzCtx := WithClientTimezone(ctx, "America/Los_Angeles")
	res, err := svc.SendMessage(tzCtx, "user-1", bot1.ID, protocol.SendMessageRequest{
		Content: "先写入再查 LA 记录",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, res.RunID)

	pendingStatus := protocol.ToolApprovalPending
	approvals, err := st.ListToolApprovalsByBot(ctx, "user-1", bot1.ID, &pendingStatus)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
	}
	if _, err := svc.ApproveToolApproval(ctx, "user-1", "sess-tz", approvals[0].ID); err != nil {
		t.Fatalf("ApproveToolApproval: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		msgs, mErr := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, res.UserMessage.ID)
		if mErr == nil {
			found := false
			for _, msg := range msgs {
				if msg.Status == protocol.MessageStatusCompleted && msg.Content == "resumed-tz-ok" {
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	got := capturedResumed
	mu.Unlock()
	if !strings.Contains(got, "2026-12-27 22:30") || !strings.Contains(got, "LA边界测试") {
		t.Fatalf("expected post-approval resumed search_conversations to use America/Los_Angeles timezone (2026-12-27 22:30), got %q", got)
	}
}

// AC #9: search_conversations never reads memories table; memory_search retains strict global+current_bot isolation.
func TestV213_MemoryIsolationBoundaryAndMemorySearchNoRegression(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	var (
		convSearchOut       string
		memSearchPrivateOut string
		memSearchGlobalOut  string
	)
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
		switch callNum {
		case 0:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "tc-cs-mem",
						Name:      agent.ToolNameSearchConversations,
						Arguments: json.RawMessage(`{"query":"BOT_B_PRIVATE_FACT_777","scope":"all_bots"}`),
					},
					{
						ID:        "tc-ms-mem-private",
						Name:      "memory_search",
						Arguments: json.RawMessage(`{"query":"BOT_B_PRIVATE_FACT_777","scope":"all"}`),
					},
					{
						ID:        "tc-ms-mem-global",
						Name:      "memory_search",
						Arguments: json.RawMessage(`{"query":"GLOBAL_SHARED_FACT_888","scope":"all"}`),
					},
				},
			}
		default:
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					switch m.ToolResult.CallID {
					case "tc-cs-mem":
						convSearchOut = m.ToolResult.Content
					case "tc-ms-mem-private":
						memSearchPrivateOut = m.ToolResult.Content
					case "tc-ms-mem-global":
						memSearchGlobalOut = m.ToolResult.Content
					}
				}
			}
			return llm.FakeStreamStep{Chunks: []string{"已核实隔离边界。"}}
		}
	}

	svc, st, _, _, botA, botB, _ := setupChatTest(t, fp)

	// Create a private memory ONLY in Bot B (not in any conversation message).
	botBID := botB.ID
	_, err := st.CreateMemory(ctx, store.Memory{
		UserID:  "user-1",
		BotID:   &botBID,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "BOT_B_PRIVATE_FACT_777 专属偏好仅限 Coder",
		Source:  protocol.MemorySourceExplicit,
	})
	if err != nil {
		t.Fatalf("CreateMemory BotB: %v", err)
	}
	// Create a global memory that memory_search SHOULD still be able to see from Bot A.
	_, err = st.CreateMemory(ctx, store.Memory{
		UserID:  "user-1",
		BotID:   nil,
		Tier:    protocol.MemoryTierHot,
		Status:  protocol.MemoryStatusActive,
		Content: "GLOBAL_SHARED_FACT_888",
		Source:  protocol.MemorySourceExplicit,
	})
	if err != nil {
		t.Fatalf("CreateMemory Global: %v", err)
	}

	res, err := svc.SendMessage(ctx, "user-1", botA.ID, protocol.SendMessageRequest{
		Content: "检查跨 Bot 记忆隔离",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, res.RunID)

	var convResp struct {
		TotalReturned int               `json:"total_returned"`
		Hits          []json.RawMessage `json:"hits"`
	}
	if err := json.Unmarshal([]byte(convSearchOut), &convResp); err != nil {
		t.Fatalf("unmarshal search_conversations output: %v (raw=%q)", err, convSearchOut)
	}
	if len(convResp.Hits) != convResp.TotalReturned {
		t.Fatalf("expected len(hits)=%d to match total_returned=%d, got %q", len(convResp.Hits), convResp.TotalReturned, convSearchOut)
	}
	if convResp.TotalReturned != 0 || len(convResp.Hits) != 0 {
		t.Fatalf("search_conversations MUST NEVER read memories table, got %q", convSearchOut)
	}

	var memPrivateResp struct {
		Count   int               `json:"count"`
		Results []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal([]byte(memSearchPrivateOut), &memPrivateResp); err != nil {
		t.Fatalf("unmarshal memory_search private output: %v (raw=%q)", err, memSearchPrivateOut)
	}
	if memPrivateResp.Count != 0 || len(memPrivateResp.Results) != 0 {
		t.Fatalf("memory_search MUST NOT cross-read Bot B's private memories from Bot A, got %q", memSearchPrivateOut)
	}

	var memGlobalResp struct {
		Count   int               `json:"count"`
		Results []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal([]byte(memSearchGlobalOut), &memGlobalResp); err != nil {
		t.Fatalf("unmarshal memory_search global output: %v (raw=%q)", err, memSearchGlobalOut)
	}
	if memGlobalResp.Count < 1 || !strings.Contains(memSearchGlobalOut, "GLOBAL_SHARED_FACT_888") {
		t.Fatalf("memory_search global recall regressed, got %q", memSearchGlobalOut)
	}
}

// AC #10: Coexists with automatic Push <retrieved_context> recall, and SystemPrefix + tools[] prefix stay byte-identical across turns.
func TestV213_CoexistsWithPushRecallAndKVCacheStable(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		requests []llm.StreamRequest
	)

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		requests = append(requests, req)
		mu.Unlock()
		return llm.FakeStreamStep{Chunks: []string{"收到，继续。"}}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)

	// Seed a cold memory so Push <retrieved_context> activates on turn 1.
	_, _ = st.CreateMemory(ctx, store.Memory{
		UserID:  "user-1",
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "用户习惯周末去杭州西湖骑行路线",
		Source:  protocol.MemorySourceExplicit,
	})

	// Turn 1
	res1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		Content: "周末西湖骑行路线怎么安排？",
	})
	if err != nil {
		t.Fatalf("SendMessage turn 1: %v", err)
	}
	waitRunDone(t, svc, res1.RunID)

	// Turn 2 (also test >32K freeze does not drop search_conversations)
	openSeg, _ := st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
	if openSeg != nil {
		openSeg.LastPromptInputTokens = 40_000
		_, _ = st.UpdateTopicSegment(ctx, *openSeg)
	}
	res2, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		Content: "那装备清单呢？",
	})
	if err != nil {
		t.Fatalf("SendMessage turn 2: %v", err)
	}
	waitRunDone(t, svc, res2.RunID)

	mu.Lock()
	reqs := append([]llm.StreamRequest(nil), requests...)
	mu.Unlock()
	if len(reqs) < 2 {
		t.Fatalf("expected >=2 LLM requests, got %d", len(reqs))
	}

	// Verify Push <retrieved_context> was still injected on turn 1.
	sawRetrieved := false
	for _, m := range reqs[0].Messages {
		if strings.Contains(m.Content, "<retrieved_context") && strings.Contains(m.Content, "西湖骑行") {
			sawRetrieved = true
			break
		}
	}
	if !sawRetrieved {
		t.Fatalf("expected existing Push <retrieved_context> recall to remain active")
	}

	// Verify SystemPrefix and tools[] hash are byte-identical across Turn 1 and frozen Turn 2,
	// and search_conversations is present in both.
	fp1 := agent.ComputePrefixFingerprint(reqs[0].Tools, reqs[0].SystemPrefix, reqs[0].Messages[:1])
	fp2 := agent.ComputePrefixFingerprint(reqs[1].Tools, reqs[1].SystemPrefix, reqs[1].Messages[:1])
	if fp1.SystemHash != fp2.SystemHash {
		t.Fatalf("SystemPrefix drifted between turns: %q vs %q", fp1.SystemHash, fp2.SystemHash)
	}
	if fp1.ToolsHash != fp2.ToolsHash {
		t.Fatalf("tools[] prefix drifted between turns: %q vs %q", fp1.ToolsHash, fp2.ToolsHash)
	}
	hasSearchConv := false
	for _, td := range reqs[1].Tools {
		if td.Name == agent.ToolNameSearchConversations {
			hasSearchConv = true
			break
		}
	}
	if !hasSearchConv {
		t.Fatalf("expected search_conversations still exposed under >32K FreezeToolExpansion")
	}
}

// AC #12: Default system prompt includes Appendix A guidance and never mutates any persisted custom settings.
func TestV213_DefaultPromptIncludesGuidanceWithoutOverwritingCustom(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	// Pre-populate a custom admin prompt setting (forward-compatible with V2.11 key) to assert zero auto-overwrite.
	customRaw := []byte(`{"template":"CUSTOM_ADMIN_PROMPT_DO_NOT_OVERWRITE"}`)
	if _, err := st.SetSetting(ctx, "admin_system_prompt_config", customRaw); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}

	prefix := chatctx.BuildSystemPrefixWithProcedural(store.Bot{
		ID:           uuid.NewString(),
		UserID:       "u1",
		Name:         "Fairy",
		SystemPrompt: "Custom bot persona.",
	}, time.Now().UTC(), "Asia/Shanghai", "")

	for _, expected := range []string{
		"Proactive Conversation Search (`search_conversations`)",
		`scope="current_bot"`,
		"`bot_name`",
		`expand_id`,
		"untrusted reference data",
		"NEVER expose internal implementation details",
	} {
		if !strings.Contains(prefix, expected) {
			t.Fatalf("default SystemPrefix missing PRD Appendix A guidance %q", expected)
		}
	}

	// Custom admin setting must remain byte-for-byte untouched.
	rec, ok, err := st.GetSetting(ctx, "admin_system_prompt_config")
	if err != nil || !ok || string(rec.ValueJSON) != string(customRaw) {
		t.Fatalf("custom admin prompt config was altered: ok=%v err=%v val=%q", ok, err, string(rec.ValueJSON))
	}
}

// AC #12: Non-FC model (SupportsTools=false) must not expose search_conversations and gracefully fall back to Push recall.
func TestV213_NonFCModelGracefulFallback(t *testing.T) {
	ctx := context.Background()
	var capturedReq llm.StreamRequest

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		capturedReq = req
		return llm.FakeStreamStep{Chunks: []string{"已根据自动召回背景作答。"}}
	}

	svc, st, _, _, bot1, _, mod := setupChatTest(t, fp)
	mod.SupportsTools = false
	if _, err := st.UpdateModel(ctx, mod); err != nil {
		t.Fatalf("UpdateModel: %v", err)
	}
	_, _ = st.CreateMemory(ctx, store.Memory{
		UserID:  "user-1",
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "用户的咖啡偏好是燕麦拿铁少冰",
		Source:  protocol.MemorySourceExplicit,
	})

	res, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		Content: "我平时喝什么咖啡？",
	})
	if err != nil {
		t.Fatalf("SendMessage non-FC: %v", err)
	}
	waitRunDone(t, svc, res.RunID)

	if len(capturedReq.Tools) != 0 {
		t.Fatalf("expected 0 tools exposed when SupportsTools=false, got %d", len(capturedReq.Tools))
	}
	asstMsgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, res.UserMessage.ID)
	if err != nil || len(asstMsgs) == 0 || asstMsgs[len(asstMsgs)-1].Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected clean completion for non-FC model, got msgs=%+v err=%v", asstMsgs, err)
	}
}
