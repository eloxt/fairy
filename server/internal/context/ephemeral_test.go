package context

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func makeTinyTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 16, G: 185, B: 129, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestValidateAndSanitizeEphemeralContextRedactsPathsAndCapsSizes(t *testing.T) {
	tinyJPEG := makeTinyTestJPEG(t)
	longSel := strings.Repeat("甲", 4500)

	ec, err := ValidateAndSanitizeEphemeralContext(&protocol.EphemeralContextDTO{
		AppName:            "Visual Studio Code",
		WindowTitle:        "main.go — /Users/alice/work/fairy/secret.txt",
		BrowserURL:         "https://github.com/eloxt/fairy/pull/42?tab=files&token=ghp_supersecret&api_key=abc#frag",
		SelectedText:       "error at C:\\Users\\alice\\project\\app.go and file:///Users/alice/notes.md " + longSel,
		ScreenshotBase64:   base64.StdEncoding.EncodeToString(tinyJPEG),
		ScreenshotMimeType: "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ValidateAndSanitizeEphemeralContext: %v", err)
	}
	if ec == nil {
		t.Fatalf("expected non-nil EphemeralContext")
	}
	if strings.Contains(ec.WindowTitle, "/Users/alice") || strings.Contains(ec.WindowTitle, "alice") {
		t.Fatalf("host path leaked in WindowTitle: %q", ec.WindowTitle)
	}
	if strings.Contains(ec.BrowserURL, "ghp_supersecret") || strings.Contains(ec.BrowserURL, "api_key") || strings.Contains(ec.BrowserURL, "#frag") {
		t.Fatalf("sensitive URL parts leaked in BrowserURL: %q", ec.BrowserURL)
	}
	if !strings.Contains(ec.BrowserURL, "tab=files") {
		t.Fatalf("expected non-sensitive query param preserved, got %q", ec.BrowserURL)
	}
	if strings.Contains(ec.SelectedText, "C:\\Users\\alice") || strings.Contains(ec.SelectedText, "file:///Users/alice") {
		t.Fatalf("host path leaked in SelectedText: %q", ec.SelectedText[:120])
	}
	if got := utf8.RuneCountInString(ec.SelectedText); got > protocol.MaxEphemeralSelectedTextRunes {
		t.Fatalf("SelectedText rune count %d exceeded %d", got, protocol.MaxEphemeralSelectedTextRunes)
	}
	if len(ec.ScreenshotData) != len(tinyJPEG) || ec.ScreenshotMimeType != "image/jpeg" {
		t.Fatalf("unexpected screenshot bytes/mime: len=%d mime=%q", len(ec.ScreenshotData), ec.ScreenshotMimeType)
	}

	block := FormatEphemeralContextBlock(ec)
	if !strings.Contains(block, `policy="current_turn_reference_only_never_persist"`) {
		t.Fatalf("missing policy header in ephemeral block: %q", block)
	}

	// Reject unsupported MIME type
	if _, err := ValidateAndSanitizeEphemeralContext(&protocol.EphemeralContextDTO{
		ScreenshotBase64:   base64.StdEncoding.EncodeToString([]byte("<svg/>")),
		ScreenshotMimeType: "image/svg+xml",
	}); err == nil {
		t.Fatalf("expected error for unsupported screenshot MIME type")
	}

	// Reject oversized screenshot (>2 MiB)
	oversized := bytes.Repeat([]byte{0xFF}, protocol.MaxEphemeralScreenshotBytes+1)
	if _, err := ValidateAndSanitizeEphemeralContext(&protocol.EphemeralContextDTO{
		ScreenshotBase64:   base64.StdEncoding.EncodeToString(oversized),
		ScreenshotMimeType: "image/jpeg",
	}); err == nil {
		t.Fatalf("expected error for oversized screenshot")
	}
}

func TestAssemblerInjectsEphemeralContextVisionAndNonVision(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.SetEmbedder(llm.NewFakeEmbedder(16))
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)

	tinyJPEG := makeTinyTestJPEG(t)
	ec := &EphemeralContext{
		AppName:            "Safari",
		WindowTitle:        "Fairy Architecture",
		BrowserURL:         "https://example.com/docs",
		SelectedText:       "Top-edge anchored explicit SetSize",
		ScreenshotData:     tinyJPEG,
		ScreenshotMimeType: "image/jpeg",
	}

	bot := store.Bot{ID: "bot-1", UserID: "user-1", Name: "Fairy", SystemPrompt: "You are Fairy."}
	visionMod := store.Model{ID: "m-vis", SupportsVision: true, ContextWindow: 128000, MaxOutputTokens: 2048}
	textMod := store.Model{ID: "m-txt", SupportsVision: false, ContextWindow: 128000, MaxOutputTokens: 2048}

	// 1. Vision model + screenshot-only turn -> gets hidden prompt, ephemeral block, AND ContentPartImage without polluting SystemPrefix
	outVis, err := asm.Assemble(ctx, AssembleInput{
		UserID:           "user-1",
		Bot:              bot,
		Model:            visionMod,
		UserMessage:      store.Message{ID: "u-1", BotID: "bot-1", Role: protocol.MessageRoleUser, Content: ""},
		EphemeralContext: ec,
	})
	if err != nil {
		t.Fatalf("Assemble vision: %v", err)
	}
	if strings.Contains(outVis.SystemPrefix, "ephemeral_context") {
		t.Fatalf("ephemeral_context must NEVER pollute cached SystemPrefix")
	}
	if len(outVis.Messages) == 0 {
		t.Fatalf("expected assembled messages")
	}
	last := outVis.Messages[len(outVis.Messages)-1]
	hasImg := false
	hasBlock := false
	for _, p := range last.Parts {
		if p.Type == llm.ContentPartImage && p.MIMEType == "image/jpeg" && len(p.Data) == len(tinyJPEG) {
			hasImg = true
		}
		if p.Type == llm.ContentPartText && strings.Contains(p.Text, "<ephemeral_context") {
			hasBlock = true
		}
	}
	if !hasImg || !hasBlock {
		t.Fatalf("expected both image part and ephemeral text block for vision model, hasImg=%v hasBlock=%v", hasImg, hasBlock)
	}

	// 2. Non-vision model -> keeps text context block, silently skips image part
	outTxt, err := asm.Assemble(ctx, AssembleInput{
		UserID:           "user-1",
		Bot:              bot,
		Model:            textMod,
		UserMessage:      store.Message{ID: "u-2", BotID: "bot-1", Role: protocol.MessageRoleUser, Content: "总结这段文字"},
		EphemeralContext: ec,
	})
	if err != nil {
		t.Fatalf("Assemble non-vision: %v", err)
	}
	lastTxt := outTxt.Messages[len(outTxt.Messages)-1]
	for _, p := range lastTxt.Parts {
		if p.Type == llm.ContentPartImage {
			t.Fatalf("non-vision model must not receive image parts")
		}
	}
	if !strings.Contains(lastTxt.Content, "<ephemeral_context") {
		t.Fatalf("expected ephemeral_context block in non-vision user content, got %q", lastTxt.Content)
	}
}
