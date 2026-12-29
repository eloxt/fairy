package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

// assertZeroBinaryInRequests enforces the Fairy V2.10 WS-B invariant:
// background / auxiliary LLM tasks MUST NEVER send image or PDF binary ContentParts
// (or ToolResult.Images) to any LLM provider.
func assertZeroBinaryInRequests(t *testing.T, pathName string, reqs []llm.StreamRequest) {
	t.Helper()
	if len(reqs) == 0 {
		t.Fatalf("[%s] expected at least 1 captured LLM request to verify zero-binary isolation, got 0", pathName)
	}
	for reqIdx, req := range reqs {
		for msgIdx, msg := range req.Messages {
			for partIdx, p := range msg.Parts {
				if p.Type == llm.ContentPartImage {
					t.Errorf("[%s] req[%d].Messages[%d].Parts[%d] leaked ContentPartImage (mime=%q, dataLen=%d)",
						pathName, reqIdx, msgIdx, partIdx, p.MIMEType, len(p.Data))
				}
				if p.Type == llm.ContentPartDocument {
					t.Errorf("[%s] req[%d].Messages[%d].Parts[%d] leaked ContentPartDocument (filename=%q, mime=%q, dataLen=%d)",
						pathName, reqIdx, msgIdx, partIdx, p.Filename, p.MIMEType, len(p.Data))
				}
			}
			if msg.ToolResult != nil && len(msg.ToolResult.Images) > 0 {
				t.Errorf("[%s] req[%d].Messages[%d].ToolResult leaked %d image(s)",
					pathName, reqIdx, msgIdx, len(msg.ToolResult.Images))
			}
			if strings.Contains(msg.Content, "data:application/pdf;base64,") || strings.Contains(msg.Content, "data:image/") {
				t.Errorf("[%s] req[%d].Messages[%d].Content contains inline data URI binary payload",
					pathName, reqIdx, msgIdx)
			}
		}
	}
}

func seedImageAndPDFAttachments(t *testing.T, st *store.MemoryStore, userID, botID, msgID string) (imgPlaceholder, pdfPlaceholder string) {
	t.Helper()
	ctx := context.Background()
	imgPlaceholder = "[曾发送图片：arch-diagram.png]"
	pdfPlaceholder = "[曾发送文档：q4-financials.pdf]"

	_, err := st.CreateAttachment(ctx, store.Attachment{
		ID:                 "att-img-" + msgID,
		UserID:             userID,
		BotID:              botID,
		MessageID:          &msgID,
		Kind:               protocol.AttachmentKindImage,
		Filename:           "arch-diagram.png",
		MIMEType:           "image/png",
		SizeBytes:          128 * 1024,
		StorageKey:         "attachments/arch-diagram.png",
		Status:             protocol.AttachmentStatusAttached,
		SummaryPlaceholder: imgPlaceholder,
	})
	if err != nil {
		t.Fatalf("CreateAttachment image: %v", err)
	}
	pages := 8
	_, err = st.CreateAttachment(ctx, store.Attachment{
		ID:                 "att-pdf-" + msgID,
		UserID:             userID,
		BotID:              botID,
		MessageID:          &msgID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "q4-financials.pdf",
		MIMEType:           "application/pdf",
		SizeBytes:          2 * 1024 * 1024,
		PageCount:          &pages,
		StorageKey:         "attachments/q4-financials.pdf",
		Status:             protocol.AttachmentStatusAttached,
		SummaryPlaceholder: pdfPlaceholder,
		ExtractedText:      "CONFIDENTIAL_RAW_PDF_BODY_DO_NOT_LEAK_TO_BG",
	})
	if err != nil {
		t.Fatalf("CreateAttachment pdf: %v", err)
	}
	return imgPlaceholder, pdfPlaceholder
}

func TestV210_BackgroundTasksZeroBinaryIsolation(t *testing.T) {
	t.Run("memory_extract", func(t *testing.T) {
		ctx := context.Background()
		fp := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{`[]`},
			Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 10},
		})
		w, st, _, bot := setupWorkerTest(t, fp)

		uMsg, err := st.CreateMessage(ctx, store.Message{
			ID:      "msg-ext-u1",
			BotID:   bot.ID,
			UserID:  "user-1",
			Role:    protocol.MessageRoleUser,
			Content: "请记住我每周五下午都会评审这份架构图和财报 PDF。",
			Status:  protocol.MessageStatusCompleted,
		})
		if err != nil {
			t.Fatalf("CreateMessage user: %v", err)
		}
		imgPH, pdfPH := seedImageAndPDFAttachments(t, st, "user-1", bot.ID, uMsg.ID)
		_, _ = st.CreateMessage(ctx, store.Message{
			ID:      "msg-ext-a1",
			BotID:   bot.ID,
			UserID:  "user-1",
			Role:    protocol.MessageRoleAssistant,
			Content: "好的，我记下了。",
			Status:  protocol.MessageStatusCompleted,
		})

		payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID})
		now := time.Now().UTC()
		_, _ = st.EnqueueJob(ctx, store.BGJob{
			Kind:      store.JobKindMemoryExtract,
			DedupeKey: "memory_extract:v210:" + bot.ID,
			Payload:   payload,
			RunAfter:  now,
		})
		processed, err := w.ProcessOne(ctx, now)
		if err != nil || !processed {
			t.Fatalf("ProcessOne memory_extract: processed=%v err=%v", processed, err)
		}

		reqs := fp.CapturedRequests()
		assertZeroBinaryInRequests(t, "memory_extract", reqs)
		combined := reqs[0].Messages[0].CombinedText()
		if !strings.Contains(combined, imgPH) || !strings.Contains(combined, pdfPH) {
			t.Fatalf("expected memory_extract prompt to use attachment placeholders (%q, %q), got:\n%s", imgPH, pdfPH, combined)
		}
	})

	t.Run("topic_compact", func(t *testing.T) {
		ctx := context.Background()
		fp := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{`{"summary":"讨论了系统架构图与 Q4 财报摘要。","key_entities":["架构图","Q4财报"]}`},
			Usage:  llm.TokenUsage{InputTokens: 140, OutputTokens: 30},
		})
		w, st, _, bot := setupWorkerTest(t, fp)
		rawCompactID, _ := json.Marshal("m1")
		_, _ = st.SetSetting(ctx, store.SettingKeyCompactModelID, rawCompactID)
		now := time.Now().UTC()

		m1, _ := st.CreateMessage(ctx, store.Message{
			ID:      "msg-cmp-u1",
			BotID:   bot.ID,
			UserID:  "user-1",
			Role:    protocol.MessageRoleUser,
			Content: "帮我结合架构图和财报 PDF 汇总风险点。",
			Status:  protocol.MessageStatusCompleted,
		})
		imgPH, pdfPH := seedImageAndPDFAttachments(t, st, "user-1", bot.ID, m1.ID)
		m2, _ := st.CreateMessage(ctx, store.Message{
			ID:      "msg-cmp-a1",
			BotID:   bot.ID,
			UserID:  "user-1",
			Role:    protocol.MessageRoleAssistant,
			Content: "已汇总关键风险点。",
			Status:  protocol.MessageStatusCompleted,
		})
		seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:       "seg-v210-compact",
			BotID:    bot.ID,
			UserID:   "user-1",
			StartSeq: m1.Seq,
			EndSeq:   m2.Seq,
			Status:   store.TopicSegmentClosed,
		})

		payload, _ := json.Marshal(map[string]string{"user_id": "user-1", "bot_id": bot.ID, "segment_id": seg.ID})
		_, _ = st.EnqueueJob(ctx, store.BGJob{
			Kind:      store.JobKindTopicCompact,
			DedupeKey: "topic_compact:" + seg.ID,
			Payload:   payload,
			RunAfter:  now,
		})
		processed, err := w.ProcessOne(ctx, now)
		if err != nil || !processed {
			t.Fatalf("ProcessOne topic_compact: processed=%v err=%v", processed, err)
		}

		reqs := fp.CapturedRequests()
		assertZeroBinaryInRequests(t, "topic_compact", reqs)
		combined := reqs[0].Messages[0].CombinedText()
		if !strings.Contains(combined, imgPH) || !strings.Contains(combined, pdfPH) {
			t.Fatalf("expected topic_compact prompt to include placeholders (%q, %q), got:\n%s", imgPH, pdfPH, combined)
		}
	})

	t.Run("topic_preheat", func(t *testing.T) {
		ctx := context.Background()
		fp := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{"用户上传了架构图与 Q4 财报 PDF 并讨论了数据分区策略。"},
			Usage:  llm.TokenUsage{InputTokens: 160, OutputTokens: 35},
		})
		w, st, bot, _, _ := setupV29PreheatTest(t, fp)
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		lastInter := now.Add(-15 * time.Minute)
		segID := "seg-v210-preheat"

		firstSeq, _ := seedRegularTurns(t, st, "user-1", bot.ID, segID, 3, now.Add(-45*time.Minute))
		u4, err := st.CreateMessage(ctx, store.Message{
			ID:             "msg-preheat-u4",
			BotID:          bot.ID,
			UserID:         "user-1",
			Role:           protocol.MessageRoleUser,
			Content:        "请顺便对照我发的两份附件检查成本假设。",
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &segID,
			CreatedAt:      now.Add(-16 * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage u4: %v", err)
		}
		imgPH, pdfPH := seedImageAndPDFAttachments(t, st, "user-1", bot.ID, u4.ID)
		parentID := u4.ID
		a4, err := st.CreateMessage(ctx, store.Message{
			ID:                  "msg-preheat-a4",
			BotID:               bot.ID,
			UserID:              "user-1",
			Role:                protocol.MessageRoleAssistant,
			Content:             "已核对成本假设，发现两处差异。",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: &parentID,
			TopicSegmentID:      &segID,
			CreatedAt:           now.Add(-15 * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateMessage a4: %v", err)
		}

		_, err = st.CreateTopicSegment(ctx, store.TopicSegment{
			ID:                    segID,
			UserID:                "user-1",
			BotID:                 bot.ID,
			StartSeq:              firstSeq,
			EndSeq:                a4.Seq,
			LastUserInteractionAt: &lastInter,
			Status:                store.TopicSegmentOpen,
		})
		if err != nil {
			t.Fatalf("CreateTopicSegment: %v", err)
		}

		enqueueTopicPreheat(t, st, "user-1", bot.ID, segID, now)
		processed, err := w.ProcessOne(ctx, now)
		if err != nil || !processed {
			t.Fatalf("ProcessOne topic_preheat: processed=%v err=%v", processed, err)
		}

		reqs := fp.CapturedRequests()
		assertZeroBinaryInRequests(t, "topic_preheat", reqs)
		combined := reqs[0].Messages[0].CombinedText()
		if !strings.Contains(combined, imgPH) || !strings.Contains(combined, pdfPH) {
			t.Fatalf("expected topic_preheat prompt to include placeholders (%q, %q), got:\n%s", imgPH, pdfPH, combined)
		}
		if strings.Contains(combined, "CONFIDENTIAL_RAW_PDF_BODY_DO_NOT_LEAK_TO_BG") {
			t.Fatalf("topic_preheat must not include raw extracted document body")
		}
	})

	t.Run("memory_sleep", func(t *testing.T) {
		ctx := context.Background()
		st := store.NewMemoryStore()
		bus := realtime.NewMemoryBus()
		usageSvc := usage.NewService(st)
		fp := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{`{"actions":[{"op":"keep","source_ids":["mem-sleep-1","mem-sleep-2"]}]}`},
			Usage:  llm.TokenUsage{InputTokens: 180, OutputTokens: 25},
		})
		router := llm.NewRouter(st, usageSvc, nil)
		router.RegisterProvider(protocol.ProviderOpenAICompat, fp)
		router.SetEmbedder(llm.NewFakeEmbedder(8))
		sc := memory.NewSleepConsolidator(st, bus, router, usageSvc, nil)

		u, err := st.CreateUser(ctx, store.User{
			ID:       "u-v210-sleep",
			Email:    "v210sleep@test.local",
			Status:   protocol.UserStatusActive,
			Timezone: "Asia/Shanghai",
		})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		_, err = st.CreateModel(ctx, store.Model{
			ID:                "m-v210-sleep",
			Provider:          protocol.ProviderOpenAICompat,
			ProviderModelID:   "qwen-sleep",
			DisplayName:       "Qwen Sleep",
			IsDefault:         true,
			IsEnabled:         true,
			ContextWindow:     64000,
			PriceInputMicros:  1000,
			PriceOutputMicros: 2000,
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}

		// Two hot memories with cosine similarity ~0.85 (within [0.75, 0.95)) to trigger Layer 3 LLM synthesis.
		vec1 := []float32{1, 0, 0, 0, 0, 0, 0, 0}
		cos85 := float32(0.85)
		sin85 := float32(math.Sqrt(1 - 0.85*0.85))
		vec2 := []float32{cos85, sin85, 0, 0, 0, 0, 0, 0}

		_, err = st.CreateMemory(ctx, store.Memory{
			ID:            "mem-sleep-1",
			UserID:        u.ID,
			Tier:          protocol.MemoryTierHot,
			Status:        protocol.MemoryStatusActive,
			Content:       "用户通常每周五复盘 Q4 财务 PDF 报告中的关键指标",
			Source:        protocol.MemorySourceAuto,
			TokenEstimate: 20,
			Version:       1,
			Embedding:     vec1,
		})
		if err != nil {
			t.Fatalf("CreateMemory 1: %v", err)
		}
		_, err = st.CreateMemory(ctx, store.Memory{
			ID:            "mem-sleep-2",
			UserID:        u.ID,
			Tier:          protocol.MemoryTierHot,
			Status:        protocol.MemoryStatusActive,
			Content:       "用户每周五会对照架构图和财务报表核对成本偏差",
			Source:        protocol.MemorySourceAuto,
			TokenEstimate: 20,
			Version:       1,
			Embedding:     vec2,
		})
		if err != nil {
			t.Fatalf("CreateMemory 2: %v", err)
		}

		now := time.Date(2026, 12, 28, 3, 10, 0, 0, time.UTC)
		run, err := sc.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
		if err != nil {
			t.Fatalf("RunForUser: %v", err)
		}
		if run.Status != store.MemorySleepStatusCompleted || run.LLMCalls < 1 {
			t.Fatalf("expected completed sleep run with >=1 Layer 3 LLM call, got status=%s llm_calls=%d", run.Status, run.LLMCalls)
		}

		assertZeroBinaryInRequests(t, "memory_sleep", fp.CapturedRequests())
	})

	t.Run("topic_routing", func(t *testing.T) {
		ctx := context.Background()
		fp := llm.NewFakeProvider(llm.FakeStreamStep{
			Chunks: []string{`{"related":false}`},
			Usage:  llm.TokenUsage{InputTokens: 95, OutputTokens: 8},
		})
		w, st, bot, _, _ := setupV29PreheatTest(t, fp)
		idleRouter := chatctx.NewIdleTopicRouter(st, w.router, w.usageSvc, nil)

		now := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)
		lastInter := now.Add(-45 * time.Minute)
		segID := "seg-v210-route"

		// Build enough history turns (>= default MinTurns=4) with both image and PDF attachments.
		var history []store.Message
		attByMsg := make(map[string][]store.Attachment)
		var firstSeq, lastSeq int64
		for i := 1; i <= 4; i++ {
			uMsg, _ := st.CreateMessage(ctx, store.Message{
				ID:             fmt.Sprintf("msg-rt-u%d", i),
				BotID:          bot.ID,
				UserID:         "user-1",
				Role:           protocol.MessageRoleUser,
				Content:        fmt.Sprintf("第 %d 轮：请继续排查 PostgreSQL 分区表性能与附件指标。", i),
				Status:         protocol.MessageStatusCompleted,
				TopicSegmentID: &segID,
				CreatedAt:      now.Add(-time.Duration(60-i*2) * time.Minute),
			})
			if firstSeq == 0 {
				firstSeq = uMsg.Seq
			}
			history = append(history, uMsg)
			if i == 4 {
				imgPH, pdfPH := seedImageAndPDFAttachments(t, st, "user-1", bot.ID, uMsg.ID)
				atts, _ := st.ListAttachmentsByMessageIDs(ctx, "user-1", []string{uMsg.ID})
				attByMsg[uMsg.ID] = atts[uMsg.ID]
				_ = imgPH
				_ = pdfPH
			}
			pID := uMsg.ID
			aMsg, _ := st.CreateMessage(ctx, store.Message{
				ID:                  fmt.Sprintf("msg-rt-a%d", i),
				BotID:               bot.ID,
				UserID:              "user-1",
				Role:                protocol.MessageRoleAssistant,
				Content:             fmt.Sprintf("第 %d 轮回复：已分析分区键与索引选择性。", i),
				Status:              protocol.MessageStatusCompleted,
				ParentUserMessageID: &pID,
				TopicSegmentID:      &segID,
				CreatedAt:           now.Add(-time.Duration(59-i*2) * time.Minute),
			})
			lastSeq = aMsg.Seq
			history = append(history, aMsg)
		}

		openSeg := &store.TopicSegment{
			ID:                    segID,
			UserID:                "user-1",
			BotID:                 bot.ID,
			StartSeq:              firstSeq,
			EndSeq:                lastSeq,
			LastUserInteractionAt: &lastInter,
			Status:                store.TopicSegmentOpen,
		}
		curPages := 4
		currentPDF := store.Attachment{
			ID:                 "att-rt-current-pdf",
			UserID:             "user-1",
			BotID:              bot.ID,
			Kind:               protocol.AttachmentKindDocument,
			Filename:           "travel-itinerary.pdf",
			MIMEType:           "application/pdf",
			SizeBytes:          512 * 1024,
			PageCount:          &curPages,
			Status:             protocol.AttachmentStatusAttached,
			SummaryPlaceholder: "[曾发送文档：travel-itinerary.pdf]",
		}
		newMsg := store.Message{
			ID:      "msg-rt-new",
			BotID:   bot.ID,
			UserID:  "user-1",
			Role:    protocol.MessageRoleUser,
			Content: "换个完全无关的话题：帮我看看这份京都行程单 PDF，明天出发需要准备什么？",
			Status:  protocol.MessageStatusCompleted,
		}

		decision, _ := idleRouter.Evaluate(ctx, chatctx.IdleRouteInput{
			UserID:             "user-1",
			BotID:              bot.ID,
			OpenSegment:        openSeg,
			ActiveHistory:      history,
			AttachmentsByMsgID: attByMsg,
			UserMessage:        newMsg,
			CurrentAttachments: []store.Attachment{currentPDF},
			Now:                now,
		})
		if !decision.Switch {
			t.Fatalf("expected L2 topic_routing decision to fire and switch=true, got %+v", decision)
		}

		reqs := fp.CapturedRequests()
		assertZeroBinaryInRequests(t, "topic_routing", reqs)
		combined := reqs[0].Messages[0].CombinedText()
		if !strings.Contains(combined, "[曾发送文档：travel-itinerary.pdf]") && !strings.Contains(combined, "travel-itinerary.pdf") {
			t.Fatalf("expected topic_routing L2 prompt to reference attachment placeholder/filename, got:\n%s", combined)
		}
	})
}
