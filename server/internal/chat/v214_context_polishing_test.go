package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV214_ChatService_EnqueuesContextPrecompactAt70PercentAndSkipsUnattended(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		// V2.11 send_message tool mode: emit visible reply via send_message on the first step of each run,
		// then finish cleanly once the tool result is returned.
		if len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Role != llm.RoleTool {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-send-v214-pre",
					Name:      agent.ToolNameSendMessage,
					Arguments: json.RawMessage(`{"text":"已收到并记录该方案。"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 6500, OutputTokens: 60},
			}
		}
		return llm.FakeStreamStep{
			Usage: llm.TokenUsage{InputTokens: 6540, OutputTokens: 10},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	// Configure a 12000-token context window model:
	// outReserve=3000 -> EffectiveWindow=9000, 70% precompact trigger=6300, 80% sync trigger=7200.
	smallMod, err := st.CreateModel(ctx, store.Model{
		ID:              "model-12k-v214",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		SupportsTools:   true,
		ContextWindow:   12000,
		MaxOutputTokens: 2000,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot1.ModelID = &smallMod.ID
	if _, err := st.UpdateBot(ctx, bot1); err != nil {
		t.Fatalf("UpdateBot: %v", err)
	}
	// Configure dedicated auxiliary compaction model (V2.12 cost red line requires aux model before enqueuing).
	auxMod, err := st.CreateModel(ctx, store.Model{
		ID:              "model-aux-compact",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "qwen-turbo",
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("CreateModel auxMod: %v", err)
	}
	rawAuxID, _ := json.Marshal(auxMod.ID)
	if _, err := st.SetSetting(ctx, "context_compact_model_id", rawAuxID); err != nil {
		t.Fatalf("SetSetting context_compact_model_id: %v", err)
	}

	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return t0 })
	svc.assembler.SetNowFunc(func() time.Time { return t0 })

	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		UserID:   "user-1",
		BotID:    bot1.ID,
		StartSeq: 1,
		EndSeq:   10,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	// Seed 5 turns (~3500 tokens + ~2000 sysPrefix + current turn < 7200 so sync 80% compaction does NOT fire,
	// while measured InputTokens=6540 sits strictly inside [6300 (70%), 7200 (80%))).
	for i := 1; i <= 5; i++ {
		uMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID:          bot1.ID,
			UserID:         "user-1",
			TopicSegmentID: &seg.ID,
			Role:           protocol.MessageRoleUser,
			Content:        fmt.Sprintf("历史轮次%d：%s", i, strings.Repeat("讨论单活时间线无感预压缩阈值和原子晋升机制。", 12)),
			Status:         protocol.MessageStatusCompleted,
			CreatedAt:      t0.Add(time.Duration(i*2-1) * time.Minute),
		})
		parentID := uMsg.ID
		_, _ = st.CreateMessage(ctx, store.Message{
			BotID:               bot1.ID,
			UserID:              "user-1",
			TopicSegmentID:      &seg.ID,
			Role:                protocol.MessageRoleAssistant,
			Content:             fmt.Sprintf("历史回复%d：%s", i, strings.Repeat("确认在 70% 触发后台异步预压缩并落盘到待生效槽位。", 12)),
			ParentUserMessageID: &parentID,
			Status:              protocol.MessageStatusCompleted,
			CreatedAt:           t0.Add(time.Duration(i*2) * time.Minute),
		})
	}

	findPrecompactJobs := func() []store.BGJob {
		jobs, _ := st.ListJobs(ctx, store.JobStatusPending)
		var out []store.BGJob
		for _, j := range jobs {
			if j.Kind == store.JobKindContextPrecompact {
				out = append(out, j)
			}
		}
		return out
	}

	// 1. Unattended scheduled message MUST NOT enqueue context_precompact.
	respSched, err := svc.SendScheduledMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "定时巡检播报",
	})
	if err != nil {
		t.Fatalf("SendScheduledMessage: %v", err)
	}
	waitRunDone(t, svc, respSched.RunID)
	if jobs := findPrecompactJobs(); len(jobs) != 0 {
		t.Fatalf("unattended scheduled message must NOT enqueue context_precompact, got %d", len(jobs))
	}

	// 2. Interactive SendMessage crossing 70% (< 80%) MUST enqueue context_precompact with dedupe_key & MaxAttempts=2!
	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "请确认一下我们刚刚梳理的预压缩状态流转方案是否完整。",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, resp.RunID)

	jobs := findPrecompactJobs()
	if len(jobs) != 1 {
		t.Fatalf("expected 1 pending context_precompact job, got %d", len(jobs))
	}
	j := jobs[0]
	if j.DedupeKey != "context_precompact:"+seg.ID || j.MaxAttempts != 2 {
		t.Fatalf("unexpected context_precompact job: %+v", j)
	}
	var payload struct {
		UserID          string `json:"user_id"`
		BotID           string `json:"bot_id"`
		SegmentID       string `json:"segment_id"`
		ContextWindow   int    `json:"context_window"`
		MaxOutputTokens int    `json:"max_output_tokens"`
	}
	if err := json.Unmarshal(j.Payload, &payload); err != nil || payload.SegmentID != seg.ID || payload.UserID != "user-1" || payload.BotID != bot1.ID || payload.ContextWindow != 12000 {
		t.Fatalf("unexpected context_precompact payload: %s (err=%v)", string(j.Payload), err)
	}
}

func TestV214_ChatService_RetryMessageClearsOverlappingPendingOnly(t *testing.T) {
	ctx := context.Background()
	var failTurn atomic.Bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if failTurn.Load() {
			return llm.FakeStreamStep{Err: fmt.Errorf("simulated upstream failure")}
		}
		// Exercise V2.11 multi-bubble send_message mode cleanly alongside V2.14 RetryMessage invalidation.
		if len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Role != llm.RoleTool {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "tc-retry-b1",
						Name:      agent.ToolNameSendMessage,
						Arguments: json.RawMessage(`{"text":"第一条气泡回复。"}`),
					},
					{
						ID:        "tc-retry-b2",
						Name:      agent.ToolNameSendMessage,
						Arguments: json.RawMessage(`{"text":"第二条气泡回复完成。"}`),
					},
				},
				Usage: llm.TokenUsage{InputTokens: 80, OutputTokens: 20},
			}
		}
		return llm.FakeStreamStep{
			Usage: llm.TokenUsage{InputTokens: 90, OutputTokens: 5},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	t0 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	// Send turn 1 (succeeds with 2 bubbles) and turn 2 (fails so u2 is retryable per V1/V2/V2.11 validation).
	r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "第一轮消息",
	})
	if err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}
	waitRunDone(t, svc, r1.RunID)

	failTurn.Store(true)
	r2, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "第二轮消息",
	})
	if err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}
	waitRunDone(t, svc, r2.RunID)

	openSeg, err := st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
	if err != nil || openSeg == nil {
		t.Fatalf("GetOpenTopicSegment: seg=%v err=%v", openSeg, err)
	}
	u2, err := st.GetMessageByID(ctx, "user-1", bot1.ID, r2.UserMessage.ID)
	if err != nil {
		t.Fatalf("GetMessageByID u2: %v", err)
	}

	// Case 1: pending_compacted_through_seq < u2.Seq -> retrying u2 (still failing) MUST preserve earlier pending summary!
	ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, "user-1", bot1.ID, openSeg.ID, 0, u2.Seq-1, "safe earlier pending", t0)
	if err != nil || !ok {
		t.Fatalf("UpdateTopicSegmentPendingCompaction earlier: ok=%v err=%v", ok, err)
	}
	retryRes1, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r2.UserMessage.ID)
	if err != nil {
		t.Fatalf("RetryMessage non-overlapping: %v", err)
	}
	waitRunDone(t, svc, retryRes1.RunID)

	segAfter1, _ := st.GetTopicSegmentByID(ctx, "user-1", openSeg.ID)
	if segAfter1.PendingCompactionSummary != "safe earlier pending" || segAfter1.PendingCompactedThroughSeq != u2.Seq-1 {
		t.Fatalf("non-overlapping RetryMessage should preserve earlier pending_*: %+v", segAfter1)
	}

	// Case 2: pending_compacted_through_seq >= u2.Seq -> retrying u2 MUST atomically clear pending_* inside InTx
	// alongside V2.11 SupersedeTurnAssistantMessages!
	failTurn.Store(false)
	ok, err = st.UpdateTopicSegmentPendingCompaction(ctx, "user-1", bot1.ID, openSeg.ID, 0, u2.Seq+1, "overlapping pending", t0.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("UpdateTopicSegmentPendingCompaction overlapping: ok=%v err=%v", ok, err)
	}
	retryRes2, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r2.UserMessage.ID)
	if err != nil {
		t.Fatalf("RetryMessage overlapping: %v", err)
	}
	waitRunDone(t, svc, retryRes2.RunID)

	segAfter2, _ := st.GetTopicSegmentByID(ctx, "user-1", openSeg.ID)
	if segAfter2.PendingCompactionSummary != "" || segAfter2.PendingCompactedThroughSeq != 0 || segAfter2.PendingCompactionCreatedAt != nil {
		t.Fatalf("overlapping RetryMessage MUST clear pending_*: %+v", segAfter2)
	}
	bubbles, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r2.UserMessage.ID)
	if err != nil || len(bubbles) < 2 {
		t.Fatalf("expected multi-bubble assistant messages persisted after retry, got len=%d err=%v", len(bubbles), err)
	}
}

// AC-8 Full E2E Closure (V2.14 + V2.13 + V2.11 + V2.10):
//   1. Extracts a real [msg:<uuid> | YYYY-MM-DD HH:MM] pointer directly from the injected V2.14 <context_summary>.
//   2. Calls real V2.13 search_conversations(expand_id="<uuid>") and verifies verbatim neighboring turns are returned.
//   3. Probes cross-tenant expand_id isolation (another user's message ID MUST return not-found with zero leakage).
//   4. Confirms NeedsAttachmentTools == true from [att:<uuid> | filename] and dereferences via real attachment_read.
//   5. Delivers the final natural-language answer via V2.11 send_message with ZERO UUID/[msg:/[att:/tool_traces leak.
func TestV214_ChatService_AC8_RealSearchConversationsExpandIDAndAttachmentReadE2E(t *testing.T) {
	ctx := context.Background()
	attID := uuid.NewString()
	otherUserID := uuid.NewString()
	otherUserMsgID := uuid.NewString()
	msgPtrRe := regexp.MustCompile(`\[msg:([0-9a-fA-F-]+)\s*\|`)

	var (
		mu                     sync.Mutex
		extractedMsgID         string
		capturedExpandOwn      string
		capturedExpandCross    string
		capturedAttRead        string
		searchToolExposed      bool
		attToolExposed         bool
		promptHasPointerGuide  bool
	)

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
		mu.Lock()
		defer mu.Unlock()

		if strings.Contains(req.SystemPrefix, "Lossless Summary Pointer Recall") &&
			strings.Contains(req.SystemPrefix, "search_conversations(expand_id=") {
			promptHasPointerGuide = true
		}
		for _, tool := range req.Tools {
			if tool.Name == agent.ToolNameSearchConversations {
				searchToolExposed = true
			}
			if tool.Name == "attachment_read" {
				attToolExposed = true
			}
		}

		if callNum == 0 {
			// Extract the real [msg:<uuid> | ...] pointer directly from the V2.14 <context_summary> message!
			for _, m := range req.Messages {
				if strings.Contains(m.Content, "<context_summary>") {
					if matches := msgPtrRe.FindStringSubmatch(m.Content); len(matches) == 2 {
						extractedMsgID = matches[1]
					}
				}
			}
			if extractedMsgID == "" {
				return llm.FakeStreamStep{Err: fmt.Errorf("missing [msg:<uuid>] pointer in <context_summary>")}
			}
			// Invoke real V2.13 search_conversations(expand_id) for own message + cross-tenant probe + real attachment_read!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "tc-v213-expand-own",
						Name:      agent.ToolNameSearchConversations,
						Arguments: json.RawMessage(fmt.Sprintf(`{"expand_id":%q}`, extractedMsgID)),
					},
					{
						ID:        "tc-v213-expand-cross",
						Name:      agent.ToolNameSearchConversations,
						Arguments: json.RawMessage(fmt.Sprintf(`{"expand_id":%q}`, otherUserMsgID)),
					},
					{
						ID:        "tc-v210-att-read",
						Name:      "attachment_read",
						Arguments: json.RawMessage(fmt.Sprintf(`{"attachment_id":%q,"offset":0,"limit":500}`, attID)),
					},
				},
				Usage: llm.TokenUsage{InputTokens: 400, OutputTokens: 50},
			}
		}

		if callNum == 1 {
			for _, m := range req.Messages {
				if m.Role != llm.RoleTool || m.ToolResult == nil {
					continue
				}
				switch m.ToolResult.CallID {
				case "tc-v213-expand-own":
					capturedExpandOwn = m.ToolResult.Content
				case "tc-v213-expand-cross":
					capturedExpandCross = m.ToolResult.Content
				case "tc-v210-att-read":
					capturedAttRead = m.ToolResult.Content
				}
			}
			// Answer in natural language via V2.11 send_message with ZERO internal UUID or [msg:/[att: leak!
			reply := "核对结果如下：此前已确认缓存淘汰策略为 REDIS_MAXMEMORY_POLICY=noeviction_v214_exact，且架构设计文档中记录的服务监听端口为 PORT_9443_SECRET_CFG。"
			rawArgs, _ := json.Marshal(map[string]string{"text": reply})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-send-ac8-final",
					Name:      agent.ToolNameSendMessage,
					Arguments: rawArgs,
				}},
				Usage: llm.TokenUsage{InputTokens: 600, OutputTokens: 60},
			}
		}

		return llm.FakeStreamStep{
			Usage: llm.TokenUsage{InputTokens: 650, OutputTokens: 10},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	svc.registry.Register(attachment.NewAttachmentToolProvider(st, func(_ context.Context, a *store.Attachment) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(a.ExtractedText)), nil
	}, nil))

	// Seed an unrelated other-tenant bot & message to verify cross-tenant isolation on expand_id.
	otherBot, err := st.CreateBot(ctx, store.Bot{ID: uuid.NewString(), UserID: otherUserID, Name: "OtherUserBot"})
	if err != nil {
		t.Fatalf("CreateBot other: %v", err)
	}
	_, err = st.CreateMessage(ctx, store.Message{
		ID:      otherUserMsgID,
		BotID:   otherBot.ID,
		UserID:  otherUserID,
		Role:    protocol.MessageRoleUser,
		Content: "TOP_SECRET_OTHER_TENANT_PAYLOAD",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage other tenant: %v", err)
	}

	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		UserID:   "user-1",
		BotID:    bot1.ID,
		StartSeq: 1,
		EndSeq:   4,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// Older turn 1 (will be compacted): carries exact config detail + design.md attachment.
	uOld, err := st.CreateMessage(ctx, store.Message{
		ID:             uuid.NewString(),
		BotID:          bot1.ID,
		UserID:         "user-1",
		TopicSegmentID: &seg.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "请记录架构红线：缓存必须设置 REDIS_MAXMEMORY_POLICY=noeviction_v214_exact，并同步归档这份设计文档。",
		Status:         protocol.MessageStatusCompleted,
		CreatedAt:      t0,
	})
	if err != nil {
		t.Fatalf("CreateMessage uOld: %v", err)
	}
	_, err = st.CreateAttachment(ctx, store.Attachment{
		ID:                 attID,
		UserID:             "user-1",
		BotID:              bot1.ID,
		MessageID:          &uOld.ID,
		Filename:           "design.md",
		MIMEType:           "text/markdown",
		SizeBytes:          128,
		Kind:               protocol.AttachmentKindDocument,
		ExtractedText:      "# Architecture\nListen port: PORT_9443_SECRET_CFG\n",
		SummaryPlaceholder: "[Markdown: design.md]",
		Status:             protocol.AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	parentID := uOld.ID
	aOld, err := st.CreateMessage(ctx, store.Message{
		ID:                  uuid.NewString(),
		BotID:               bot1.ID,
		UserID:              "user-1",
		TopicSegmentID:      &seg.ID,
		Role:                protocol.MessageRoleAssistant,
		ParentUserMessageID: &parentID,
		Content:             "已完整记录 REDIS_MAXMEMORY_POLICY=noeviction_v214_exact 与 design.md 文档。",
		Status:              protocol.MessageStatusCompleted,
		CreatedAt:           t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMessage aOld: %v", err)
	}

	// Compact past uOld & aOld so ONLY the V2.14 4-section summary with [msg:<uOld.ID>] & [att:<attID>] remains!
	compactedSummary := fmt.Sprintf(
		"## 核心目标与当前进展\n- 评审缓存与端口架构规范。\n## 已敲定结论与约束\n- 缓存策略详见原文 [msg:%s | 2026-12-29 10:00]。\n## 待办与下一步\n- 核对端口配置。\n## 关键实体与原文指针\n- [msg:%s | 2026-12-29 10:00] 缓存策略原文\n- [att:%s | design.md] 架构设计文档",
		uOld.ID, uOld.ID, attID,
	)
	if _, err := st.UpdateTopicSegmentCompaction(ctx, "user-1", seg.ID, store.TopicSegmentCompactionPatch{
		CompactionSummary:   compactedSummary,
		CompactedThroughSeq: aOld.Seq,
		CompactionState:     store.CompactionStateNormal,
	}); err != nil {
		t.Fatalf("UpdateTopicSegmentCompaction: %v", err)
	}

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "把之前压缩掉的缓存淘汰策略精确参数和 design.md 里的监听端口再帮我核对一遍。",
	})
	if err != nil {
		t.Fatalf("SendMessage AC-8: %v", err)
	}
	waitRunDone(t, svc, resp.RunID)

	mu.Lock()
	gotPromptGuide := promptHasPointerGuide
	gotSearchExposed := searchToolExposed
	gotAttExposed := attToolExposed
	gotExtractedID := extractedMsgID
	gotExpandOwn := capturedExpandOwn
	gotExpandCross := capturedExpandCross
	gotAttRead := capturedAttRead
	mu.Unlock()

	if !gotPromptGuide {
		t.Fatalf("AC-8 failed: SystemPrefix missing V2.14 Lossless Summary Pointer Recall guidance")
	}
	if !gotSearchExposed {
		t.Fatalf("AC-8 failed: real V2.13 search_conversations tool was NOT exposed")
	}
	if !gotAttExposed {
		t.Fatalf("AC-8 failed: attachment_read tool was NOT exposed when compacted summary had [att:...]")
	}
	if gotExtractedID != uOld.ID {
		t.Fatalf("AC-8 failed: extracted msg pointer %q != expected %q", gotExtractedID, uOld.ID)
	}
	if !strings.Contains(gotExpandOwn, "REDIS_MAXMEMORY_POLICY=noeviction_v214_exact") || !strings.Contains(gotExpandOwn, aOld.ID) {
		t.Fatalf("AC-8 failed: real V2.13 search_conversations(expand_id) did not return verbatim neighboring turns: %q", gotExpandOwn)
	}
	if strings.Contains(gotExpandCross, "TOP_SECRET_OTHER_TENANT_PAYLOAD") {
		t.Fatalf("SECURITY FAILURE: cross-tenant expand_id leaked another user's message: %q", gotExpandCross)
	}
	if !strings.Contains(gotAttRead, "PORT_9443_SECRET_CFG") {
		t.Fatalf("AC-8 failed: attachment_read did not return attachment content: %q", gotAttRead)
	}

	// Verify final persisted assistant bubble has both dereferenced facts, ZERO UUID/[msg:/[att: leak,
	// and ZERO search_conversations tool_traces leak.
	asstMsgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
	if err != nil || len(asstMsgs) == 0 {
		t.Fatalf("ListTurnAssistantMessages: len=%d err=%v", len(asstMsgs), err)
	}
	finalMsg := asstMsgs[len(asstMsgs)-1]
	if !strings.Contains(finalMsg.Content, "REDIS_MAXMEMORY_POLICY=noeviction_v214_exact") ||
		!strings.Contains(finalMsg.Content, "PORT_9443_SECRET_CFG") {
		t.Fatalf("expected both dereferenced facts in final reply, got: %q", finalMsg.Content)
	}
	for _, forbidden := range []string{uOld.ID, attID, "[msg:", "[att:", "search_conversations"} {
		if strings.Contains(finalMsg.Content, forbidden) {
			t.Fatalf("assistant reply leaked internal pointer/UUID/tool name %q: %q", forbidden, finalMsg.Content)
		}
	}
	for _, tr := range finalMsg.ToolTraces {
		if tr.ToolName == agent.ToolNameSearchConversations {
			t.Fatalf("search_conversations must never leak into persisted tool_traces: %+v", finalMsg.ToolTraces)
		}
	}
}

func TestV214_R1_ScheduleContextPrecompact_DebounceCooldownAndHotTailBaseline(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)

	// Model: ContextWindow=12000, MaxOutputTokens=2000 -> outReserve=3000, EffectiveWindow=9000,
	// PrecompactTriggerTokens(70%)=6300, TargetTokens(55%)=4950, KeptBudgetTokens(80% of target)=3960.
	smallMod, err := st.CreateModel(ctx, store.Model{
		ID:              "model-12k-p1-3",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		SupportsTools:   true,
		ContextWindow:   12000,
		MaxOutputTokens: 2000,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	bot1.ModelID = &smallMod.ID
	if _, err := st.UpdateBot(ctx, bot1); err != nil {
		t.Fatalf("UpdateBot: %v", err)
	}
	auxMod, _ := st.CreateModel(ctx, store.Model{
		ID: "model-aux-p1-3", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "qwen-turbo",
	})
	rawAuxID, _ := json.Marshal(auxMod.ID)
	_, _ = st.SetSetting(ctx, "context_compact_model_id", rawAuxID)

	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	now := t0
	svc.SetNowFunc(func() time.Time { return now })

	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		UserID:   "user-1",
		BotID:    bot1.ID,
		StartSeq: 1,
		EndSeq:   12,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// Seed 6 turns: turns 1..2 covered by pending snapshot, turns 3..6 are the 4 kept hot-tail turns.
	var pendingSeq int64
	for i := 1; i <= 6; i++ {
		uMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleUser,
			Content: fmt.Sprintf("热尾轮次%d：简短确认", i), TokenCount: 20, Status: protocol.MessageStatusCompleted,
			CreatedAt: t0.Add(time.Duration(i) * time.Minute),
		})
		parentID := uMsg.ID
		aMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID, Content: fmt.Sprintf("回复%d：收到", i), TokenCount: 20,
			Status: protocol.MessageStatusCompleted, CreatedAt: t0.Add(time.Duration(i)*time.Minute + 5*time.Second),
		})
		if i == 2 {
			pendingSeq = aMsg.Seq
		}
	}

	// Segment is at 71% waterline (6500 >= 6300) with a valid pending snapshot created at t0.
	if err := st.UpdateTopicSegmentPromptTelemetry(ctx, "user-1", seg.ID, 6500, 6500, false, store.CompactionStateNormal); err != nil {
		t.Fatalf("UpdateTopicSegmentPromptTelemetry: %v", err)
	}
	ok, err := st.UpdateTopicSegmentPendingCompaction(ctx, "user-1", bot1.ID, seg.ID, 0, pendingSeq, "valid 71% pending snapshot", t0)
	if err != nil || !ok {
		t.Fatalf("UpdateTopicSegmentPendingCompaction: ok=%v err=%v", ok, err)
	}

	countPendingJobs := func() int {
		jobs, _ := st.ListJobs(ctx, store.JobStatusPending)
		n := 0
		for _, j := range jobs {
			if j.Kind == store.JobKindContextPrecompact {
				n++
			}
		}
		return n
	}

	addShortTurn := func(label string, ts time.Time) {
		uMsg, _ := st.CreateMessage(ctx, store.Message{
			BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleUser,
			Content: label, TokenCount: 15, Status: protocol.MessageStatusCompleted, CreatedAt: ts,
		})
		pid := uMsg.ID
		_, _ = st.CreateMessage(ctx, store.Message{
			BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
			ParentUserMessageID: &pid, Content: "好的", TokenCount: 15, Status: protocol.MessageStatusCompleted, CreatedAt: ts.Add(time.Second),
		})
	}

	// 1. Within 60s cooldown (+20s): even with a huge scheduled broadcast + short turn, MUST NOT re-enqueue.
	now = t0.Add(20 * time.Second)
	_, _ = st.CreateMessage(ctx, store.Message{
		BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
		ParentUserMessageID: nil, Content: "定时任务大段播报", TokenCount: 20000, Status: protocol.MessageStatusCompleted, CreatedAt: now,
	})
	addShortTurn("短消息1", now)
	svc.scheduleContextPrecompact(ctx, bot1, seg.ID)
	if n := countPendingJobs(); n != 0 {
		t.Fatalf("within 60s cooldown must NOT re-enqueue context_precompact, got %d", n)
	}

	// 2. Past 60s cooldown (+90s), 2nd consecutive short turn (4 hot-tail + 2 new = 6 < 4+3=7)
	// plus scheduled broadcast ignored: MUST STILL NOT re-enqueue!
	now = t0.Add(90 * time.Second)
	addShortTurn("短消息2", now)
	svc.scheduleContextPrecompact(ctx, bot1, seg.ID)
	if n := countPendingJobs(); n != 0 {
		t.Fatalf("2 short turns after 71%% pending snapshot (total 6 < MinKeep(4)+Delta(3)=7) must NOT re-enqueue, got %d", n)
	}

	// 3. 3rd new turn past 60s cooldown (4 hot-tail + 3 new = 7 >= 4+3): NOW re-enqueues!
	now = t0.Add(120 * time.Second)
	addShortTurn("短消息3", now)
	svc.scheduleContextPrecompact(ctx, bot1, seg.ID)
	if n := countPendingJobs(); n != 1 {
		t.Fatalf("3rd new turn past cooldown (total 7 >= 7) MUST re-enqueue context_precompact, got %d", n)
	}
}
