package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV214_ChatService_EnqueuesContextPrecompactAt70PercentAndSkipsUnattended(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Chunks: []string{"已收到并记录该方案。"},
			Usage:  llm.TokenUsage{InputTokens: 4600, OutputTokens: 60},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	// Configure an 8000-token context window model: EffectiveWindow=6400, 70% trigger=4480, 80%=5120.
	smallMod, err := st.CreateModel(ctx, store.Model{
		ID:              "model-8k-v214",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		SupportsTools:   true,
		ContextWindow:   8000,
		MaxOutputTokens: 512,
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
	// Seed 5 turns (~3500 tokens + ~800 sysPrefix + current turn => ~4600 tokens, strictly in [70%, 80%)).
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
	if err := json.Unmarshal(j.Payload, &payload); err != nil || payload.SegmentID != seg.ID || payload.UserID != "user-1" || payload.BotID != bot1.ID || payload.ContextWindow != 8000 {
		t.Fatalf("unexpected context_precompact payload: %s (err=%v)", string(j.Payload), err)
	}
}

func TestV214_ChatService_RetryMessageClearsOverlappingPendingOnly(t *testing.T) {
	ctx := context.Background()
	var failTurn atomic.Bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		if failTurn.Load() {
			return llm.FakeStreamStep{Err: fmt.Errorf("simulated upstream failure")}
		}
		return llm.FakeStreamStep{
			Chunks: []string{"回复完成。"},
			Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 20},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	t0 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	// Send turn 1 (succeeds) and turn 2 (fails so u2 is retryable per V1/V2 validation).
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

	// Case 2: pending_compacted_through_seq >= u2.Seq -> retrying u2 MUST atomically clear pending_* inside InTx!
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
}

func TestV214_ChatService_CompactedAttachmentPointerDereferenceEndToEnd(t *testing.T) {
	ctx := context.Background()
	attID := uuid.NewString()
	var stepCount atomic.Int32
	var toolExposed atomic.Bool

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		for _, tool := range req.Tools {
			if tool.Name == "attachment_read" {
				toolExposed.Store(true)
			}
		}
		if stepCount.Add(1) == 1 {
			// Verify the compacted summary pointer was presented in context, then call attachment_read(attachment_id).
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc-att-deref-1",
					Name:      "attachment_read",
					Arguments: json.RawMessage(fmt.Sprintf(`{"attachment_id":%q,"offset":0,"limit":500}`, attID)),
				}},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
			}
		}
		// Step 2: Confirm tool result returned the attachment content, and answer in natural language with ZERO UUID leak!
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil && strings.Contains(m.ToolResult.Content, "PORT_9443_SECRET_CFG") {
				return llm.FakeStreamStep{
					Chunks: []string{"根据之前上传的架构设计文档，服务监听端口配置为 PORT_9443_SECRET_CFG。"},
					Usage:  llm.TokenUsage{InputTokens: 300, OutputTokens: 40},
				}
			}
		}
		return llm.FakeStreamStep{
			Chunks: []string{"未能读取到附件内容"},
			Usage:  llm.TokenUsage{InputTokens: 300, OutputTokens: 20},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	svc.registry.Register(attachment.NewAttachmentToolProvider(st, func(_ context.Context, a *store.Attachment) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(a.ExtractedText)), nil
	}, nil))
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       uuid.NewString(),
		UserID:   "user-1",
		BotID:    bot1.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	uOld, _ := st.CreateMessage(ctx, store.Message{
		BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleUser,
		Content: "这是设计文档", Status: protocol.MessageStatusCompleted,
	})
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
	aOld, _ := st.CreateMessage(ctx, store.Message{
		BotID: bot1.ID, UserID: "user-1", TopicSegmentID: &seg.ID, Role: protocol.MessageRoleAssistant,
		ParentUserMessageID: &parentID, Content: "已阅读", Status: protocol.MessageStatusCompleted,
	})
	// Compact past uOld & aOld so ONLY the summary pointer [att:<attID> | design.md] remains in active context!
	compactedSummary := fmt.Sprintf("## 核心目标与当前进展\n- 评审设计文档。\n## 已敲定结论与约束\n- 详见文档。\n## 待办与下一步\n- 核对端口配置。\n## 关键实体与原文指针\n- [att:%s | design.md]", attID)
	if _, err := st.UpdateTopicSegmentCompaction(ctx, "user-1", seg.ID, store.TopicSegmentCompactionPatch{
		CompactionSummary:   compactedSummary,
		CompactedThroughSeq: aOld.Seq,
		CompactionState:     store.CompactionStateNormal,
	}); err != nil {
		t.Fatalf("UpdateTopicSegmentCompaction: %v", err)
	}

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "刚才那个设计文档里写的服务端口是多少？",
	})
	if err != nil {
		t.Fatalf("SendMessage deref: %v", err)
	}
	waitRunDone(t, svc, resp.RunID)

	if !toolExposed.Load() {
		t.Fatalf("AC-8 failed: attachment_read tool was NOT exposed when compacted summary had [att:...]")
	}
	msgs, _, _, err := st.ListMessages(ctx, store.MessageListFilter{UserID: "user-1", BotID: bot1.ID, Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var lastAssistant store.Message
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant {
			lastAssistant = m
		}
	}
	if !strings.Contains(lastAssistant.Content, "PORT_9443_SECRET_CFG") {
		t.Fatalf("expected dereferenced attachment content in reply, got: %q", lastAssistant.Content)
	}
	if strings.Contains(lastAssistant.Content, attID) || strings.Contains(lastAssistant.Content, "[att:") {
		t.Fatalf("assistant reply leaked internal pointer or UUID: %q", lastAssistant.Content)
	}
}
