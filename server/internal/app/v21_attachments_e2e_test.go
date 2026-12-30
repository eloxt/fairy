package app_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func newV21TestEnv(t *testing.T, fp *llm.FakeProvider, attStorage attachment.AttachmentStorage, supportsVision bool) (*testEnv, string, protocol.BotDTO, protocol.AdminModelDTO) {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-super-secret-jwt-key-32-bytes!",
		AccessTokenTTL:         15 * time.Minute,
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
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	if fp == nil {
		fp = llm.NewFakeProvider()
	}
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	if attStorage == nil {
		attStorage = attachment.NewMemoryAttachmentStorage()
	}
	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:         router,
		AttachmentStorage: attStorage,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap: %v", err)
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

	login := env.loginOwner(t)
	token := login.AccessToken

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		SupportsVision:  supportsVision,
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}
	model := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	if len(bots) == 0 {
		t.Fatalf("expected default fairy bot")
	}
	return env, token, bots[0], model
}

func makeSizedPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeV21Docx(t *testing.T, bodyText string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	docXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Design Spec</w:t></w:r></w:p>
    <w:p><w:r><w:t>%s</w:t></w:r></w:p>
  </w:body>
</w:document>`, bodyText)
	fw, _ := zw.Create("word/document.xml")
	_, _ = fw.Write([]byte(docXML))
	ct, _ := zw.Create("[Content_Types].xml")
	_, _ = ct.Write([]byte(`<Types/>`))
	if err := zw.Close(); err != nil {
		t.Fatalf("close docx zip: %v", err)
	}
	return buf.Bytes()
}

func makeV21TextPDF(text string) []byte {
	escaped := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(text)
	stream := fmt.Sprintf("BT\n/F1 12 Tf\n72 720 Td\n(%s) Tj\nET\n", escaped)
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 6)
	writeObj := func(num int, body string) {
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 >>`)
	writeObj(3, `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>`)
	writeObj(4, `<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`)
	writeObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))
	xrefOffset := buf.Len()
	buf.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

func uploadAttachment(t *testing.T, baseURL, botID, token, filename, contentType string, data []byte) (*http.Response, []byte) {
	t.Helper()
	return doMultipartAvatarUpload(t, baseURL, http.MethodPost, "/v1/bots/"+botID+"/attachments", token, "file", filename, contentType, data)
}

func waitForAssistantReady(t *testing.T, env *testEnv, botID, token string, minAssistantCount int) []protocol.MessageDTO {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, raw := env.doJSON(t, http.MethodGet, "/v1/bots/"+botID+"/messages?limit=50", token, nil)
		if resp.StatusCode == http.StatusOK {
			msgs := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
			ready := 0
			for _, m := range msgs {
				if m.Role == protocol.MessageRoleAssistant && (m.Status == protocol.MessageStatusCompleted || m.Status == protocol.MessageStatusFailed) {
					ready++
				}
			}
			if ready >= minAssistantCount {
				return msgs
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d completed assistant messages", minAssistantCount)
	return nil
}

func TestV21_UploadDownloadThumbnailSecurityAndPermissions(t *testing.T) {
	env, ownerToken, fairyBot, _ := newV21TestEnv(t, nil, nil, true)

	// 1. Upload PNG -> 201 Created, download content & thumbnail with security headers & ETag 304.
	pngBytes := makeSizedPNG(t, 640, 480, color.RGBA{R: 30, G: 120, B: 220, A: 255})
	resp, raw := uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "截屏 2026.png", "image/png", pngBytes)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload PNG status=%d body=%s", resp.StatusCode, string(raw))
	}
	attPNG := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	if attPNG.Kind != protocol.AttachmentKindImage || attPNG.Status != protocol.AttachmentStatusPending || attPNG.ThumbnailURL == "" {
		t.Fatalf("unexpected PNG DTO: %+v", attPNG)
	}
	if attPNG.Width == nil || *attPNG.Width != 640 || attPNG.Height == nil || *attPNG.Height != 480 {
		t.Fatalf("unexpected PNG dims: %+v", attPNG)
	}

	// GET /v1/attachments/{id} (alias of /content) returns raw binary bytes + security headers.
	resp, raw = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID, ownerToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, pngBytes) {
		t.Fatalf("GET /v1/attachments/{id} failed: status=%d len=%d want=%d", resp.StatusCode, len(raw), len(pngBytes))
	}

	// GET content + security headers + ETag 304
	resp, body := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID+"/content", ownerToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, pngBytes) {
		t.Fatalf("GET content status=%d len=%d want=%d", resp.StatusCode, len(body), len(pngBytes))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header: %q", resp.Header.Get("X-Content-Type-Options"))
	}
	if resp.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatalf("missing sandbox CSP header: %q", resp.Header.Get("Content-Security-Policy"))
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "private") {
		t.Fatalf("unexpected Cache-Control: %q", resp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "inline;") || !strings.Contains(resp.Header.Get("Content-Disposition"), "filename*=UTF-8''") {
		t.Fatalf("unexpected image Content-Disposition: %q", resp.Header.Get("Content-Disposition"))
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag on content response")
	}
	resp304, _ := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID+"/content", ownerToken, "", etag, nil)
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for matching ETag, got %d", resp304.StatusCode)
	}

	// GET thumbnail + ETag 304
	respThumb, thumbBody := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID+"/thumbnail", ownerToken, "", "", nil)
	if respThumb.StatusCode != http.StatusOK || len(thumbBody) == 0 {
		t.Fatalf("GET thumbnail status=%d len=%d", respThumb.StatusCode, len(thumbBody))
	}
	if respThumb.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatalf("thumbnail missing CSP: %q", respThumb.Header.Get("Content-Security-Policy"))
	}
	thumbETag := respThumb.Header.Get("ETag")
	respThumb304, _ := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID+"/thumbnail", ownerToken, "", thumbETag, nil)
	if respThumb304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 for thumbnail ETag, got %d", respThumb304.StatusCode)
	}

	// 2. Upload text PDF, .docx, Markdown, and unreadable scanned PDF.
	resp, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "spec.docx", "", makeV21Docx(t, "Core V2.1 multimodal rules"))
	if resp.StatusCode != http.StatusCreated || decodeEnvelope[protocol.AttachmentDTO](t, raw).Data.Kind != protocol.AttachmentKindDocument {
		t.Fatalf("upload docx failed: %d %s", resp.StatusCode, string(raw))
	}
	attDocx := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	respDocx, _ := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attDocx.ID+"/content", ownerToken, "", "", nil)
	if respDocx.StatusCode != http.StatusOK || !strings.Contains(respDocx.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("expected attachment Content-Disposition for docx, got status=%d header=%q", respDocx.StatusCode, respDocx.Header.Get("Content-Disposition"))
	}
	resp, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "paper.pdf", "application/pdf", makeV21TextPDF("Pure Go PDF reader extracts clean paragraphs without CGO."))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload text PDF failed: %d %s", resp.StatusCode, string(raw))
	}
	attPDF := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	if attPDF.IsScannedPDF {
		t.Fatalf("text PDF should not be scanned: %+v", attPDF)
	}

	corruptPDF := []byte("%PDF-1.7\n1 0 obj\n<< /Filter /JBIG2Decode /Encrypt true >>\nendobj\n%%EOF\n")
	resp, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "scan.pdf", "application/pdf", corruptPDF)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload scanned/unreadable PDF failed: %d %s", resp.StatusCode, string(raw))
	}
	attScan := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	if attScan.Kind != protocol.AttachmentKindDocument || attScan.MIMEType != protocol.AttachmentMIMEPDF {
		t.Fatalf("expected PDF document DTO, got %+v", attScan)
	}
	for _, jargon := range []string{"JBIG2", "DCTDecode", "FlateDecode"} {
		if strings.Contains(strings.ToUpper(attScan.ParseWarning), strings.ToUpper(jargon)) {
			t.Fatalf("parse_warning leaked PDF jargon %q: %s", jargon, attScan.ParseWarning)
		}
	}

	// 3. Security rejections via HTTP.
	// >10 MiB image -> 413
	hugePNG := make([]byte, protocol.MaxImageAttachmentBytes+128)
	copy(hugePNG, pngBytes)
	resp, _ = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "huge.png", "image/png", hugePNG)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf(">10MiB image status=%d, want 413", resp.StatusCode)
	}
	// SVG spoofed as .png -> 400
	resp, _ = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "evil.png", "image/png", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("SVG spoofed as png status=%d, want 400", resp.StatusCode)
	}
	// 5K Retina PNG (5120x10) is accepted under 8192x8192 / 32M pixel limit; >8192px PNG -> 400.
	retinaPNG := makeSizedPNG(t, 5120, 10, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	resp, _ = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "retina5k.png", "image/png", retinaPNG)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("5120x10 PNG status=%d, want 201", resp.StatusCode)
	}
	widePNG := makeSizedPNG(t, 8200, 10, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	resp, _ = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "wide.png", "image/png", widePNG)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf(">8192px PNG status=%d, want 400", resp.StatusCode)
	}
	// 30-byte VP8X stub -> 400
	var vp8x bytes.Buffer
	vp8x.WriteString("RIFF")
	_ = binary.Write(&vp8x, binary.LittleEndian, uint32(22))
	vp8x.WriteString("WEBP")
	vp8x.WriteString("VP8X")
	_ = binary.Write(&vp8x, binary.LittleEndian, uint32(10))
	vp8x.Write([]byte{0, 0, 0, 0, 7, 0, 0, 7, 0, 0})
	resp, _ = uploadAttachment(t, env.server.URL, fairyBot.ID, ownerToken, "stub.webp", "image/webp", vp8x.Bytes())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("VP8X stub status=%d, want 400", resp.StatusCode)
	}

	// 4. Pending user blocked with 403 ERR_ACCOUNT_PENDING; approved other user gets 404 on owner's attachment.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "bob@fairy.test",
		Password: "BobPassword123!",
		Nickname: "Bob",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register bob: %d %s", resp.StatusCode, string(raw))
	}
	bobUser := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob@fairy.test",
		Password: "BobPassword123!",
		DeviceID: "bob-dev",
		Platform: protocol.PlatformMacOS,
	})
	bobToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	resp, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, bobToken, "bob.png", "image/png", pngBytes)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(protocol.ErrAccountPending)) {
		t.Fatalf("pending user upload expected 403 ERR_ACCOUNT_PENDING, got %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID+"/content", bobToken, "", "", nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(protocol.ErrAccountPending)) {
		t.Fatalf("pending user download expected 403 ERR_ACCOUNT_PENDING, got %d %s", resp.StatusCode, string(raw))
	}

	// Approve Bob -> Bob must still receive 404 when accessing owner's attachment.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bobUser.ID+"/approve", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve bob failed: %d", resp.StatusCode)
	}
	resp, _ = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/attachments/"+attPNG.ID+"/content", bobToken, "", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user attachment content expected 404, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/attachments/"+attPNG.ID, bobToken, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user attachment delete expected 404, got %d", resp.StatusCode)
	}
}

func TestV21_VisionCapabilityPreflightAndAuthMe(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{Chunks: []string{"Got it!"}})
	env, token, fairyBot, model := newV21TestEnv(t, fp, nil, false) // supports_vision = false

	// 1. /v1/auth/me exposes active_model_supports_vision=false without leaking model name.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/auth/me", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/auth/me status=%d body=%s", resp.StatusCode, string(raw))
	}
	me := decodeEnvelope[protocol.MeResponse](t, raw).Data
	if me.ActiveModelSupportsVision {
		t.Fatalf("expected active_model_supports_vision=false, got true")
	}
	if strings.Contains(string(raw), "claude-sonnet-4") {
		t.Fatalf("/v1/auth/me must not expose model name: %s", string(raw))
	}

	// 2. Upload PNG + Markdown doc.
	pngBytes := makeSizedPNG(t, 32, 32, color.RGBA{R: 10, G: 200, B: 50, A: 255})
	_, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "photo.png", "image/png", pngBytes)
	attPNG := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data

	_, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "notes.md", "text/markdown", []byte("# Notes\nHello text doc"))
	attDoc := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data

	// Sending image when supports_vision=false -> 400 ERR_VISION_NOT_SUPPORTED.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "what is in this picture?",
		AttachmentIDs: []string{attPNG.ID},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), string(protocol.ErrVisionNotSupported)) {
		t.Fatalf("expected 400 ERR_VISION_NOT_SUPPORTED, got %d %s", resp.StatusCode, string(raw))
	}

	// Sending Markdown document on non-vision model MUST succeed!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "summarize notes",
		AttachmentIDs: []string{attDoc.ID},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("doc send on non-vision model failed: %d %s", resp.StatusCode, string(raw))
	}
	waitForAssistantReady(t, env, fairyBot.ID, token, 1)

	// 3. Admin toggles supports_vision=true -> /v1/auth/me reflects true & pending PNG now sends cleanly.
	visionTrue := true
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/models/"+model.ID, token, protocol.UpdateModelRequest{
		SupportsVision: &visionTrue,
	})
	if resp.StatusCode != http.StatusOK || !decodeEnvelope[protocol.AdminModelDTO](t, raw).Data.SupportsVision {
		t.Fatalf("patch supports_vision=true failed: %d %s", resp.StatusCode, string(raw))
	}
	_, raw = env.doJSON(t, http.MethodGet, "/v1/auth/me", token, nil)
	if !decodeEnvelope[protocol.MeResponse](t, raw).Data.ActiveModelSupportsVision {
		t.Fatalf("expected active_model_supports_vision=true after admin update")
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "now describe this image",
		AttachmentIDs: []string{attPNG.ID},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("image send after enabling vision failed: %d %s", resp.StatusCode, string(raw))
	}
	waitForAssistantReady(t, env, fairyBot.ID, token, 2)
}

func TestV21_MultimodalChatLifecycle_AttachmentOnly_Retry_DeletePending_AndSSE(t *testing.T) {
	// Step 1 fails so RetryMessage can recover the failed assistant turn while reusing the bound image attachment.
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{Err: errors.New("upstream 503 transient")},
		llm.FakeStreamStep{Chunks: []string{"Retried: I see a blue square."}},
	)
	memAttStore := attachment.NewMemoryAttachmentStorage()
	env, token, fairyBot, _ := newV21TestEnv(t, fp, memAttStore, true)

	// Subscribe to user SSE stream to confirm message_created carries attachment metadata.
	sseCh, cancelSSE := subscribeUserEventsSSE(t, env.server.URL, token)
	defer cancelSSE()

	// Upload two images: one to send attachment-only, one to delete while pending.
	pngBytes := makeSizedPNG(t, 40, 40, color.RGBA{R: 0, G: 80, B: 255, A: 255})
	_, raw := uploadAttachment(t, env.server.URL, fairyBot.ID, token, "blue.png", "image/png", pngBytes)
	attSend := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data

	_, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "discard.png", "image/png", pngBytes)
	attDiscard := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data

	if memAttStore.Count() != 2 {
		t.Fatalf("expected 2 blobs in storage, got %d", memAttStore.Count())
	}

	// Delete pending attachment -> 200 OK & physical blob immediately removed.
	resp, raw := env.doJSON(t, http.MethodDelete, "/v1/attachments/"+attDiscard.ID, token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE pending attachment status=%d body=%s", resp.StatusCode, string(raw))
	}
	if memAttStore.Count() != 1 {
		t.Fatalf("expected pending blob deleted immediately, count=%d", memAttStore.Count())
	}

	// Reject >5 attachments per message.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "too many",
		AttachmentIDs: []string{"a1", "a2", "a3", "a4", "a5", "a6"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf(">5 attachments status=%d, want 400", resp.StatusCode)
	}

	// Send attachment-only message (content == "").
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "",
		AttachmentIDs: []string{attSend.ID},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("attachment-only send status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendRes := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	if sendRes.UserMessage.Content != "" {
		t.Fatalf("DB user message content must remain empty for attachment-only turn, got %q", sendRes.UserMessage.Content)
	}
	if len(sendRes.UserMessage.Attachments) != 1 || sendRes.UserMessage.Attachments[0].Status != protocol.AttachmentStatusAttached {
		t.Fatalf("expected 1 attached DTO on user message, got %+v", sendRes.UserMessage.Attachments)
	}

	// Verify SSE message_created event carried the attachment metadata.
	ev := waitForUserEvent(t, sseCh, protocol.UserEventMessageCreated)
	rawEvData, err := json.Marshal(ev.Data)
	if err != nil {
		t.Fatalf("marshal SSE message_created data: %v", err)
	}
	var evPayload protocol.MessageCreatedEventData
	if err := json.Unmarshal(rawEvData, &evPayload); err != nil {
		t.Fatalf("unmarshal SSE message_created: %v", err)
	}
	if len(evPayload.Message.Attachments) != 1 || evPayload.Message.Attachments[0].ID != attSend.ID {
		t.Fatalf("SSE message_created missing attachment metadata: %+v", evPayload)
	}

	// Wait for the 0-body failed run to finish (P1-6 deletes the empty failed assistant placeholder while keeping the user message retryable).
	_ = readAllSSE(t, env.server.URL+"/v1/runs/"+sendRes.RunID+"/stream", token, "")

	// Verify bot last_message_preview for attachment-only turn.
	_, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	if bots[0].LastMessagePreview == "" {
		t.Fatalf("expected non-empty last_message_preview")
	}

	// Verify LLM request 1 received hidden prompt + ContentPartImage.
	reqs := fp.CapturedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 LLM request, got %d", len(reqs))
	}
	lastMsg := reqs[0].Messages[len(reqs[0].Messages)-1]
	if !lastMsg.HasImageParts() {
		t.Fatalf("expected ContentPartImage on LLM request 1, got %+v", lastMsg)
	}
	if !strings.Contains(lastMsg.CombinedText(), "Please review the attached file(s) and reply accordingly.") {
		t.Fatalf("expected hidden prompt for attachment-only message, got %q", lastMsg.CombinedText())
	}

	// Deleting already-attached attachment must fail with 409.
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/attachments/"+attSend.ID, token, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("DELETE attached attachment status=%d, want 409", resp.StatusCode)
	}

	// RetryMessage reuses the bound image attachment seamlessly after the failed turn.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages/"+sendRes.UserMessage.ID+"/retry", token, nil)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("RetryMessage status=%d body=%s", resp.StatusCode, string(raw))
	}
	// Wait until the new completed assistant message appears (count >= 1 completed, ignoring superseded).
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, mraw := env.doJSON(t, http.MethodGet, "/v1/bots/"+fairyBot.ID+"/messages?limit=50", token, nil)
		msgs := decodeEnvelope[protocol.ListMessagesResponse](t, mraw).Data.Messages
		done := false
		for _, m := range msgs {
			if m.Role == protocol.MessageRoleAssistant && m.Status == protocol.MessageStatusCompleted && strings.Contains(m.Content, "Retried:") {
				done = true
				break
			}
		}
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	reqs = fp.CapturedRequests()
	if len(reqs) < 2 {
		t.Fatalf("expected 2 LLM requests after retry, got %d", len(reqs))
	}
	retryLast := reqs[1].Messages[len(reqs[1].Messages)-1]
	if !retryLast.HasImageParts() {
		t.Fatalf("expected RetryMessage to re-send bound image part, got %+v", retryLast)
	}
}

func TestV21_FidelityWindowDecay_PromptCaching_QuoteReanchor_AndMemoryExtract(t *testing.T) {
	var t1DocID string
	var readToolSawSecret bool
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		// Step 0 (Turn 1 step 1): invoke Track B attachment_read on alpha.md.
		if callIdx == 0 && t1DocID != "" {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "call_v21_read_alpha",
					Name:      "attachment_read",
					Arguments: json.RawMessage(fmt.Sprintf(`{"attachment_id":%q,"mode":"full"}`, t1DocID)),
				}},
			}
		}
		// Step 1 (Turn 1 step 2): confirm attachment_read returned the secret token cleanly.
		if callIdx == 1 {
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && strings.Contains(m.ToolResult.Content, "ALPHA_SECRET_DOC_TOKEN_9876") {
					readToolSawSecret = true
				}
			}
			return llm.FakeStreamStep{Chunks: []string{"Acknowledged."}}
		}
		// Turns 2..5 (callIdx 2..5) are chat turns; subsequent background memory_extract call expects JSON.
		if callIdx >= 6 {
			return llm.FakeStreamStep{Chunks: []string{`{"memories":[]}`}}
		}
		return llm.FakeStreamStep{Chunks: []string{"Acknowledged."}}
	}
	env, token, fairyBot, _ := newV21TestEnv(t, fp, nil, true)

	pngBytes := makeSizedPNG(t, 32, 32, color.RGBA{R: 255, G: 100, B: 0, A: 255})

	// Turn 1: PNG + Markdown doc with >220 chars intro before unique body marker ALPHA_SECRET_DOC_TOKEN_9876
	// so summary_placeholder (<=160 runes) does not contain the body marker, proving Track B on-demand read + memory_extract isolation.
	alphaBody := "# Alpha Architecture Specification\n" +
		strings.Repeat("Background context overview for the Fairy multimodal attachment pipeline design and testing. ", 3) +
		"\n\n## Deep Detail\nContains ALPHA_SECRET_DOC_TOKEN_9876 for verification."
	_, raw := uploadAttachment(t, env.server.URL, fairyBot.ID, token, "chart1.png", "image/png", pngBytes)
	t1Img := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	_, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "alpha.md", "text/markdown", []byte(alphaBody))
	t1Doc := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	t1DocID = t1Doc.ID

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "Check alpha doc and chart",
		AttachmentIDs: []string{t1Img.ID, t1Doc.ID},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 1 send failed: %d %s", resp.StatusCode, string(raw))
	}
	turn1UserMsgID := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.UserMessage.ID
	waitForAssistantReady(t, env, fairyBot.ID, token, 1)

	reqs := fp.CapturedRequests()
	if len(reqs) < 2 {
		t.Fatalf("expected >=2 LLM calls in Turn 1 (tool call + final answer), got %d", len(reqs))
	}
	sysPrefixTurn1 := reqs[0].SystemPrefix
	turn1Last := reqs[0].Messages[len(reqs[0].Messages)-1]
	if !turn1Last.HasImageParts() || !strings.Contains(turn1Last.CombinedText(), "<attached_file ") || !strings.Contains(turn1Last.CombinedText(), t1Doc.ID) {
		t.Fatalf("turn 1 missing Track A image or V2.10 Track B attached_file handle: %+v", turn1Last)
	}
	if strings.Contains(turn1Last.CombinedText(), "ALPHA_SECRET_DOC_TOKEN_9876") {
		t.Fatalf("V2.10 Track B must NOT pre-stuff full document body into user message: %q", turn1Last.CombinedText())
	}
	if !readToolSawSecret {
		t.Fatalf("expected attachment_read tool to return ALPHA_SECRET_DOC_TOKEN_9876 on demand")
	}

	// Turns 2, 3, 4: three short follow-up attachment-bearing turns in the SAME active topic segment.
	for i := 2; i <= 4; i++ {
		_, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, fmt.Sprintf("doc%d.md", i), "text/markdown", []byte(fmt.Sprintf("Document %d payload.", i)))
		att := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
		resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
			Content:       fmt.Sprintf("继续看 %d", i),
			AttachmentIDs: []string{att.ID},
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("turn %d send failed: %d %s", i, resp.StatusCode, string(raw))
		}
		waitForAssistantReady(t, env, fairyBot.ID, token, i)
	}

	reqs = fp.CapturedRequests()
	if len(reqs) < 5 {
		t.Fatalf("expected >=5 LLM requests, got %d", len(reqs))
	}
	req4 := reqs[len(reqs)-1]
	// Prompt Caching: Segment 1 SystemPrefix must remain byte-for-byte identical across multimodal turns!
	if req4.SystemPrefix != sysPrefixTurn1 {
		t.Fatalf("Segment 1 SystemPrefix mutated between Turn 1 and Turn 4 (breaks Prompt Caching)!\nTurn 1: %q\nTurn 4: %q", sysPrefixTurn1, req4.SystemPrefix)
	}
	// V2.7/V2.10: Turn 1 in req4 retains its frozen <attached_file> handle and image part for zero KV cache prefix mutation!
	foundTurn1 := false
	for _, m := range req4.Messages {
		if m.Role == llm.RoleUser && strings.Contains(m.CombinedText(), "Check alpha doc and chart") {
			foundTurn1 = true
			if !m.HasImageParts() {
				t.Fatalf("V2.7: Turn 1 image should remain intact while total active images (4) < offload threshold (8)")
			}
			if !strings.Contains(m.CombinedText(), "<attached_file ") || !strings.Contains(m.CombinedText(), t1Doc.ID) {
				t.Fatalf("V2.10: Turn 1 frozen Track B handle should remain intact until checkpoint compaction: %q", m.CombinedText())
			}
		}
	}
	if !foundTurn1 {
		t.Fatalf("Turn 1 message not found in req4.Messages: %+v", req4.Messages)
	}

	// Turn 5: Quote Turn 1 -> re-anchors Turn 1's Track B handle AND image into current turn!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:          "Look back at that quoted message and tell me the token and image color",
		ReplyToMessageID: &turn1UserMsgID,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 5 quote send failed: %d %s", resp.StatusCode, string(raw))
	}
	waitForAssistantReady(t, env, fairyBot.ID, token, 5)

	reqs = fp.CapturedRequests()
	req5 := reqs[len(reqs)-1]
	req5Last := req5.Messages[len(req5.Messages)-1]
	if !req5Last.HasImageParts() {
		t.Fatalf("quoted Turn 1 image was not re-anchored into Turn 5: %+v", req5Last)
	}
	if !strings.Contains(req5Last.CombinedText(), t1Doc.ID) {
		t.Fatalf("quoted Turn 1 Track B doc handle was not re-anchored into Turn 5: %q", req5Last.CombinedText())
	}

	// Memory extraction background job must receive ONLY summary_placeholder, never full doc text or images.
	ctx := context.Background()
	users, err := env.store.ListUsers(ctx, "")
	if err != nil || len(users) == 0 {
		t.Fatalf("list users: %v", err)
	}
	payload, _ := json.Marshal(map[string]string{
		"user_id": users[0].ID,
		"bot_id":  fairyBot.ID,
	})
	if _, err := env.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "test-mem-extract-v21",
		Payload:   payload,
		RunAfter:  time.Now().UTC().Add(-time.Second),
	}); err != nil {
		t.Fatalf("enqueue memory_extract: %v", err)
	}
	beforeCount := len(fp.CapturedRequests())
	if processed, err := env.app.Worker.ProcessOne(ctx, time.Now().UTC()); err != nil || !processed {
		t.Fatalf("ProcessOne memory_extract: processed=%v err=%v", processed, err)
	}
	afterReqs := fp.CapturedRequests()
	if len(afterReqs) <= beforeCount {
		t.Fatalf("expected memory_extract LLM call")
	}
	memReq := afterReqs[len(afterReqs)-1]
	memPrompt := memReq.Messages[0].CombinedText()
	if strings.Contains(memPrompt, "ALPHA_SECRET_DOC_TOKEN_9876") {
		t.Fatalf("memory_extract must NOT include full document body, got: %q", memPrompt)
	}
	if !strings.Contains(memPrompt, "[Image: chart1.png") || !strings.Contains(memPrompt, "[Text: alpha.md") {
		t.Fatalf("memory_extract should include pure-English summary_placeholder for both image and document attachments, got: %q", memPrompt)
	}
	for _, m := range memReq.Messages {
		if m.HasImageParts() {
			t.Fatalf("memory_extract must NOT include raw image parts")
		}
	}
}

func TestV21_LocalFSStorage_BotDeleteCascade_AndOrphanPendingGC(t *testing.T) {
	// Point TMPDIR to a non-existent path to prove read_only: true container compatibility end-to-end!
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "nonexistent-readonly-tmp"))

	attDir := filepath.Join(t.TempDir(), "attachments")
	fsStore, err := attachment.NewLocalFSStorage(attDir)
	if err != nil {
		t.Fatalf("NewLocalFSStorage: %v", err)
	}
	fp := llm.NewFakeProvider(llm.FakeStreamStep{Chunks: []string{"Saved on disk."}})
	env, token, fairyBot, _ := newV21TestEnv(t, fp, fsStore, true)

	// 1. Create a custom bot, upload 1 attached PNG + 1 pending MD, verify both exist on disk.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots", token, protocol.CreateBotRequest{
		Name: "TempBot",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create bot: %d %s", resp.StatusCode, string(raw))
	}
	tempBot := decodeEnvelope[protocol.BotDTO](t, raw).Data

	pngBytes := makeSizedPNG(t, 24, 24, color.RGBA{R: 50, G: 150, B: 200, A: 255})
	_, raw = uploadAttachment(t, env.server.URL, tempBot.ID, token, "bound.png", "image/png", pngBytes)
	boundAtt := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data

	_, raw = uploadAttachment(t, env.server.URL, tempBot.ID, token, "pending.md", "text/markdown", []byte("pending file"))
	pendingAtt := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+tempBot.ID+"/messages", token, protocol.SendMessageRequest{
		Content:       "keep this image",
		AttachmentIDs: []string{boundAtt.ID},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send on tempBot: %d %s", resp.StatusCode, string(raw))
	}
	waitForAssistantReady(t, env, tempBot.ID, token, 1)

	ctx := context.Background()
	users, err := env.store.ListUsers(ctx, "")
	if err != nil || len(users) == 0 {
		t.Fatalf("list users: %v", err)
	}
	ownerID := users[0].ID
	boundRec, err := env.store.GetAttachmentByID(ctx, ownerID, boundAtt.ID)
	if err != nil {
		t.Fatalf("get bound rec: %v", err)
	}
	pendingRec, err := env.store.GetAttachmentByID(ctx, ownerID, pendingAtt.ID)
	if err != nil {
		t.Fatalf("get pending rec: %v", err)
	}
	boundDiskPath := filepath.Join(attDir, filepath.FromSlash(boundRec.StorageKey))
	pendingDiskPath := filepath.Join(attDir, filepath.FromSlash(pendingRec.StorageKey))
	if _, err := os.Stat(boundDiskPath); err != nil {
		t.Fatalf("expected bound blob on disk: %v", err)
	}
	if _, err := os.Stat(pendingDiskPath); err != nil {
		t.Fatalf("expected pending blob on disk: %v", err)
	}

	// Delete bot -> both DB rows AND physical files on disk must be removed!
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+tempBot.ID, token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete tempBot: %d %s", resp.StatusCode, string(raw))
	}
	if _, err := os.Stat(boundDiskPath); !os.IsNotExist(err) {
		t.Fatalf("bound blob still exists after bot delete: %v", err)
	}
	if _, err := os.Stat(pendingDiskPath); !os.IsNotExist(err) {
		t.Fatalf("pending blob still exists after bot delete: %v", err)
	}

	// 2. Orphan pending attachment (>24h old) on fairyBot is swept by attachment_gc worker job!
	_, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "orphan.png", "image/png", pngBytes)
	orphanAtt := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	orphanRec, err := env.store.GetAttachmentByID(ctx, ownerID, orphanAtt.ID)
	if err != nil {
		t.Fatalf("get orphan rec: %v", err)
	}
	orphanDiskPath := filepath.Join(attDir, filepath.FromSlash(orphanRec.StorageKey))
	if _, err := os.Stat(orphanDiskPath); err != nil {
		t.Fatalf("expected orphan blob on disk: %v", err)
	}

	// Advance clock by 25 hours via Worker GC run (and verify ProcessOne handles attachment_gc job).
	futureNow := time.Now().UTC().Add(25 * time.Hour)
	swept, flushed, err := env.app.AttachmentSvc.RunGC(ctx, futureNow)
	if err != nil || swept != 1 || flushed < 1 {
		t.Fatalf("RunGC(+25h) = (swept=%d, flushed=%d, err=%v), want swept=1 flushed>=1", swept, flushed, err)
	}
	if _, err := os.Stat(orphanDiskPath); !os.IsNotExist(err) {
		t.Fatalf("orphan blob still exists after RunGC: %v", err)
	}
	if _, err := env.store.GetAttachmentByID(ctx, ownerID, orphanAtt.ID); err == nil {
		t.Fatalf("orphan DB row still exists after RunGC")
	}

	// Also confirm Worker.ProcessOne executes an enqueued attachment_gc job cleanly.
	if _, err := env.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindAttachmentGC,
		DedupeKey: "test-attachment-gc-v21",
		Payload:   []byte(`{}`),
		RunAfter:  time.Now().UTC().Add(-time.Second),
	}); err != nil {
		t.Fatalf("enqueue attachment_gc: %v", err)
	}
	if processed, err := env.app.Worker.ProcessOne(ctx, time.Now().UTC()); err != nil || !processed {
		t.Fatalf("ProcessOne attachment_gc: processed=%v err=%v", processed, err)
	}
}

func TestV21_AppStartupFailsFastWhenDataDirUnwritable(t *testing.T) {
	// Point DataDir to an existing regular file so MkdirAll(DataDir/attachments) MUST fail cleanly
	// instead of silently falling back to ephemeral in-memory storage (P1-6).
	blockingFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockingFile, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	cfg := config.Config{
		Addr:            ":0",
		Mode:            config.ModeAll,
		DataDir:         blockingFile,
		JWTSecret:       "test-secret-0123456789abcdef0123456789",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
	}
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = memBus.Close()
		_ = memCache.Close()
	})
	if _, err := app.NewWithOptions(cfg, store.NewMemoryStore(), memBus, memCache, app.Options{}); err == nil {
		t.Fatalf("expected app.NewWithOptions to fail fast when DataDir is unwritable/invalid, got nil error")
	}
}

func TestV21_CodeMarkupAndHTMLUploadSafeDownloadHeaders(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{Chunks: []string{"Reviewed code files."}})
	env, token, fairyBot, _ := newV21TestEnv(t, fp, nil, true)

	// 1. .vue with <script setup> and <svg> must upload cleanly.
	vueCode := []byte("<template><svg viewBox=\"0 0 16 16\"></svg></template>\n<script setup lang=\"ts\">\nconst msg = 'ok'\n</script>\n")
	resp, raw := uploadAttachment(t, env.server.URL, fairyBot.ID, token, "App.vue", "text/plain", vueCode)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected .vue upload 201, got %d %s", resp.StatusCode, string(raw))
	}

	// 2. .md with inline <svg> example must upload cleanly.
	mdCode := []byte("# Icons\n```xml\n<svg><circle r=\"4\"/></svg>\n```\n")
	resp, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "icons.md", "text/markdown", mdCode)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected .md upload 201, got %d %s", resp.StatusCode, string(raw))
	}

	// 3. .html uploads cleanly and downloads strictly as text/plain + attachment + nosniff + sandbox CSP.
	htmlCode := []byte("<!doctype html><html><body><script>alert(1)</script><p>Doc</p></body></html>")
	resp, raw = uploadAttachment(t, env.server.URL, fairyBot.ID, token, "spec.html", "text/html", htmlCode)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected .html upload 201, got %d %s", resp.StatusCode, string(raw))
	}
	htmlDTO := decodeEnvelope[protocol.AttachmentDTO](t, raw).Data
	if htmlDTO.MIMEType != "text/plain; charset=utf-8" {
		t.Fatalf("expected .html stored MIME text/plain; charset=utf-8, got %q", htmlDTO.MIMEType)
	}

	dlReq, _ := http.NewRequest(http.MethodGet, env.server.URL+"/v1/attachments/"+htmlDTO.ID, nil)
	dlReq.Header.Set("Authorization", "Bearer "+token)
	dlResp, err := http.DefaultClient.Do(dlReq)
	if err != nil {
		t.Fatalf("GET html attachment: %v", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 downloading .html attachment, got %d", dlResp.StatusCode)
	}
	if ct := dlResp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("expected Content-Type text/plain; charset=utf-8, got %q", ct)
	}
	if cd := dlResp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
		t.Fatalf("expected attachment Content-Disposition, got %q", cd)
	}
	if xcto := dlResp.Header.Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", xcto)
	}
	if csp := dlResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("expected sandbox Content-Security-Policy, got %q", csp)
	}
}
