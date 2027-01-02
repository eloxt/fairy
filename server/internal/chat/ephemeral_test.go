package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func encodeMiniJPEG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 50, G: 120, B: 200, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestSendMessageEphemeralContextInjectedAndNeverPersisted(t *testing.T) {
	var mu sync.Mutex
	var capturedReqs []llm.StreamRequest

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		mu.Lock()
		capturedReqs = append(capturedReqs, req)
		mu.Unlock()
		return sendMsgStep("tc-eph-1", "这是基于当前页面的简明解释。", llm.TokenUsage{InputTokens: 20, OutputTokens: 10})
	}

	svc, st, _, _, bot1, _, mod := setupChatTest(t, fp)
	mod.SupportsVision = true
	_, _ = st.UpdateModel(context.Background(), mod)

	secretMarker := "UNIQUE_EPHEMERAL_SELECTED_SNIPPET_98765"
	resp, err := svc.SendMessage(context.Background(), "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "这段报错什么意思？",
		EphemeralContext: &protocol.EphemeralContextDTO{
			AppName:            "Visual Studio Code",
			WindowTitle:        "server.go — /Users/secretuser/work/fairy",
			BrowserURL:         "https://example.com/issue/9?token=do_not_leak&view=full",
			SelectedText:       secretMarker,
			ScreenshotBase64:   encodeMiniJPEG(t),
			ScreenshotMimeType: "image/jpeg",
		},
	})
	if err != nil {
		t.Fatalf("SendMessage with ephemeral context: %v", err)
	}
	waitRunDone(t, svc, resp.RunID)

	// 1. Verify LLM received sanitized ephemeral context + image part
	mu.Lock()
	if len(capturedReqs) == 0 {
		mu.Unlock()
		t.Fatalf("expected LLM request")
	}
	req0 := capturedReqs[0]
	mu.Unlock()

	foundBlock := false
	foundPathAndQuery := false
	foundImg := false
	for _, m := range req0.Messages {
		if strings.Contains(m.Content, secretMarker) {
			foundBlock = true
		}
		if strings.Contains(m.Content, "/Users/secretuser/work/fairy") && strings.Contains(m.Content, "token=do_not_leak") {
			foundPathAndQuery = true
		}
		for _, p := range m.Parts {
			if p.Type == llm.ContentPartText {
				if strings.Contains(p.Text, secretMarker) {
					foundBlock = true
				}
				if strings.Contains(p.Text, "/Users/secretuser/work/fairy") && strings.Contains(p.Text, "token=do_not_leak") {
					foundPathAndQuery = true
				}
			}
			if p.Type == llm.ContentPartImage && p.MIMEType == "image/jpeg" {
				foundImg = true
			}
		}
	}
	if !foundBlock || !foundPathAndQuery || !foundImg {
		t.Fatalf("expected LLM to receive verbatim ephemeral text block (including path & URL params) and screenshot image, foundBlock=%v foundPathAndQuery=%v foundImg=%v", foundBlock, foundPathAndQuery, foundImg)
	}

	// 2. Verify ZERO bytes of ephemeral context were persisted to messages, attachments, or memories
	msgs, _, _, err := st.ListMessages(context.Background(), store.MessageListFilter{
		UserID: "user-1",
		BotID:  bot1.ID,
		Limit:  20,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, secretMarker) || strings.Contains(m.Content, "ephemeral_context") {
			t.Fatalf("ephemeral context leaked into persisted message %s: %q", m.ID, m.Content)
		}
	}
	msgIDs := []string{resp.UserMessage.ID}
	for _, m := range msgs {
		msgIDs = append(msgIDs, m.ID)
	}
	atts, err := st.ListAttachmentsByMessageIDs(context.Background(), "user-1", msgIDs)
	if err != nil {
		t.Fatalf("ListAttachmentsByMessageIDs: %v", err)
	}
	if len(atts) != 0 {
		t.Fatalf("ephemeral screenshot must never be persisted in attachments table, got %d", len(atts))
	}
	mems, err := st.ListMemories(context.Background(), store.MemoryFilter{
		UserID: "user-1",
	})
	if err != nil {
		t.Fatalf("ListMemories: %v", err)
	}
	for _, mem := range mems {
		if strings.Contains(mem.Content, secretMarker) {
			t.Fatalf("ephemeral context leaked into memories: %q", mem.Content)
		}
	}

	// 3. Turn 2 from Main Window (EphemeralContext=nil): continues on same Bot timeline WITHOUT re-injecting Turn 1's ephemeral context
	resp2, err := svc.SendMessage(context.Background(), "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "在主窗口继续展开说说解决方案",
	})
	if err != nil {
		t.Fatalf("Turn 2 SendMessage: %v", err)
	}
	waitRunDone(t, svc, resp2.RunID)

	mu.Lock()
	if len(capturedReqs) < 2 {
		mu.Unlock()
		t.Fatalf("expected 2 LLM requests, got %d", len(capturedReqs))
	}
	req1 := capturedReqs[1]
	mu.Unlock()

	sawTurn1Question := false
	for _, m := range req1.Messages {
		if strings.Contains(m.Content, "这段报错什么意思？") {
			sawTurn1Question = true
		}
		if strings.Contains(m.Content, secretMarker) || strings.Contains(m.Content, "ephemeral_context") {
			t.Fatalf("Turn 1 ephemeral context must NOT leak into Turn 2: %q", m.Content)
		}
	}
	if !sawTurn1Question {
		t.Fatalf("expected Turn 2 on main window to continue Turn 1's bot timeline")
	}
}

func TestSendScheduledMessageUnattendedStripsEphemeralContext(t *testing.T) {
	var mu sync.Mutex
	var capturedReqs []llm.StreamRequest

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		mu.Lock()
		capturedReqs = append(capturedReqs, req)
		mu.Unlock()
		return sendMsgStep("tc-eph-2", "已处理定时消息。", llm.TokenUsage{InputTokens: 20, OutputTokens: 10})
	}

	svc, st, _, _, bot1, _, mod := setupChatTest(t, fp)
	mod.SupportsVision = true
	_, _ = st.UpdateModel(context.Background(), mod)

	// 1. Screenshot-only unattended request MUST be rejected because EphemeralContext is stripped on entry.
	_, err := svc.SendScheduledMessage(context.Background(), "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "",
		EphemeralContext: &protocol.EphemeralContextDTO{
			ScreenshotBase64:   encodeMiniJPEG(t),
			ScreenshotMimeType: "image/jpeg",
		},
	})
	if err == nil {
		t.Fatal("expected unattended screenshot-only scheduled send to fail validation after stripping EphemeralContext")
	}

	// 2. Content + EphemeralContext unattended request MUST succeed with ZERO ephemeral context leaked to LLM.
	secretMarker := "UNATTENDED_SHOULD_STRIP_EPHEMERAL_54321"
	resp, err := svc.SendScheduledMessage(context.Background(), "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "定时提醒：检查日报",
		EphemeralContext: &protocol.EphemeralContextDTO{
			AppName:            "SecretApp",
			WindowTitle:        "SecretTitle",
			SelectedText:       secretMarker,
			ScreenshotBase64:   encodeMiniJPEG(t),
			ScreenshotMimeType: "image/jpeg",
		},
	})
	if err != nil {
		t.Fatalf("SendScheduledMessage with content: %v", err)
	}
	waitRunDone(t, svc, resp.RunID)

	mu.Lock()
	defer mu.Unlock()
	if len(capturedReqs) != 1 {
		t.Fatalf("expected 1 LLM request, got %d", len(capturedReqs))
	}
	for _, m := range capturedReqs[0].Messages {
		if strings.Contains(m.Content, secretMarker) || strings.Contains(m.Content, "ephemeral_context") {
			t.Fatalf("unattended send leaked ephemeral context to LLM: %q", m.Content)
		}
		for _, p := range m.Parts {
			if p.Type == llm.ContentPartImage {
				t.Fatalf("unattended send must never pass ephemeral screenshot to LLM")
			}
			if strings.Contains(p.Text, secretMarker) || strings.Contains(p.Text, "ephemeral_context") {
				t.Fatalf("unattended send leaked ephemeral context in part: %q", p.Text)
			}
		}
	}
}
