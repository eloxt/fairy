package context

import (
	"bytes"
	stdctx "context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type stubAttachmentStorage struct {
	blobs map[string][]byte
}

func (s *stubAttachmentStorage) Put(_ stdctx.Context, key string, r io.Reader, _ int64) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if s.blobs == nil {
		s.blobs = make(map[string][]byte)
	}
	s.blobs[key] = b
	return nil
}

func (s *stubAttachmentStorage) Open(_ stdctx.Context, key string) (io.ReadCloser, error) {
	b, ok := s.blobs[key]
	if !ok {
		return nil, fmt.Errorf("missing blob %s", key)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *stubAttachmentStorage) Delete(_ stdctx.Context, key string) error {
	delete(s.blobs, key)
	return nil
}

func (s *stubAttachmentStorage) Exists(_ stdctx.Context, key string) (bool, error) {
	_, ok := s.blobs[key]
	return ok, nil
}

func (s *stubAttachmentStorage) Driver() string { return "stub" }

func (s *stubAttachmentStorage) Bucket() string { return "" }

func intPtr(v int) *int { return &v }

func TestResolveAttachmentDelivery_Boundaries(t *testing.T) {
	opts := AttachmentDeliveryOptions{
		SupportsVision:            true,
		ProviderSupportsNativePDF: true,
		NativePDFUnsupported:      false,
	}

	// Exact boundary: 10 MiB and 20 pages -> Track A direct PDF.
	okPDF := store.Attachment{
		ID:        "att_ok",
		Kind:      protocol.AttachmentKindDocument,
		MIMEType:  protocol.AttachmentMIMEPDF,
		Filename:  "ok.pdf",
		SizeBytes: MaxNativePDFBytes,
		PageCount: intPtr(MaxNativePDFPages),
	}
	if got := ResolveAttachmentDelivery(okPDF, opts); got != DeliveryDirectPDF {
		t.Fatalf("10MiB/20p PDF: got %s, want %s", got, DeliveryDirectPDF)
	}

	// 10 MiB + 1 byte -> Track B handle.
	tooBig := okPDF
	tooBig.SizeBytes = MaxNativePDFBytes + 1
	if got := ResolveAttachmentDelivery(tooBig, opts); got != DeliveryToolHandle {
		t.Fatalf(">10MiB PDF: got %s, want %s", got, DeliveryToolHandle)
	}

	// 21 pages -> Track B handle.
	tooManyPages := okPDF
	tooManyPages.PageCount = intPtr(MaxNativePDFPages + 1)
	if got := ResolveAttachmentDelivery(tooManyPages, opts); got != DeliveryToolHandle {
		t.Fatalf(">20p PDF: got %s, want %s", got, DeliveryToolHandle)
	}

	// Unknown page count (nil or 0) -> Track B handle.
	unknownPages := okPDF
	unknownPages.PageCount = nil
	if got := ResolveAttachmentDelivery(unknownPages, opts); got != DeliveryToolHandle {
		t.Fatalf("nil pages PDF: got %s, want %s", got, DeliveryToolHandle)
	}
	zeroPages := okPDF
	zeroPages.PageCount = intPtr(0)
	if got := ResolveAttachmentDelivery(zeroPages, opts); got != DeliveryToolHandle {
		t.Fatalf("0 pages PDF: got %s, want %s", got, DeliveryToolHandle)
	}

	// Encrypted PDF -> Track B handle.
	encrypted := okPDF
	encrypted.IsEncrypted = true
	if got := ResolveAttachmentDelivery(encrypted, opts); got != DeliveryToolHandle {
		t.Fatalf("encrypted PDF: got %s, want %s", got, DeliveryToolHandle)
	}

	// Provider unsupported -> Track B handle.
	noProvOpts := opts
	noProvOpts.ProviderSupportsNativePDF = false
	if got := ResolveAttachmentDelivery(okPDF, noProvOpts); got != DeliveryToolHandle {
		t.Fatalf("unsupported provider PDF: got %s, want %s", got, DeliveryToolHandle)
	}

	// CompatStore remembered refusal -> Track B handle.
	compatOpts := opts
	compatOpts.NativePDFUnsupported = true
	if got := ResolveAttachmentDelivery(okPDF, compatOpts); got != DeliveryToolHandle {
		t.Fatalf("compat-refused PDF: got %s, want %s", got, DeliveryToolHandle)
	}

	// Offloaded PDF -> DeliveryOffloadedHandle.
	offloadedOpts := opts
	offloadedOpts.Offloaded = true
	if got := ResolveAttachmentDelivery(okPDF, offloadedOpts); got != DeliveryOffloadedHandle {
		t.Fatalf("offloaded PDF: got %s, want %s", got, DeliveryOffloadedHandle)
	}

	// Non-PDF documents always Track B.
	for _, tc := range []struct {
		name string
		mime string
	}{
		{"a.xlsx", protocol.AttachmentMIMEXLSX},
		{"b.docx", protocol.AttachmentMIMEDOCX},
		{"c.pptx", protocol.AttachmentMIMEPPTX},
		{"d.csv", "text/csv"},
		{"e.go", "text/plain"},
		{"f.txt", "text/plain"},
	} {
		att := store.Attachment{Kind: protocol.AttachmentKindDocument, Filename: tc.name, MIMEType: tc.mime, SizeBytes: 1024}
		if got := ResolveAttachmentDelivery(att, opts); got != DeliveryToolHandle {
			t.Fatalf("%s: got %s, want %s", tc.name, got, DeliveryToolHandle)
		}
	}
}

func TestFormatAttachedFileHandle_EscapingAndAttributes(t *testing.T) {
	h := FormatAttachedFileHandle(store.Attachment{
		ID:          `att_1"2<3>`,
		Kind:        protocol.AttachmentKindDocument,
		Filename:    `Q3 & "Budget" <2026>.pdf`,
		MIMEType:    protocol.AttachmentMIMEPDF,
		SizeBytes:   2 * 1024 * 1024,
		PageCount:   intPtr(14),
		IsEncrypted: true,
	}, true)
	want := `<attached_file id="att_1&quot;2&lt;3&gt;" name="Q3 &amp; &quot;Budget&quot; &lt;2026&gt;.pdf" type="pdf" size="2 MB" pages="14" encrypted="true" status="offloaded" />`
	if h != want {
		t.Fatalf("handle mismatch:\ngot:  %s\nwant: %s", h, want)
	}

	// Without optional attributes: no pages, no encrypted, no status.
	xlsx := FormatAttachedFileHandle(store.Attachment{
		ID:        "att_xlsx",
		Kind:      protocol.AttachmentKindDocument,
		Filename:  "sales.xlsx",
		MIMEType:  protocol.AttachmentMIMEXLSX,
		SizeBytes: 1536,
	}, false)
	if strings.Contains(xlsx, "pages=") || strings.Contains(xlsx, "encrypted=") || strings.Contains(xlsx, "status=") {
		t.Fatalf("unexpected optional attrs in %s", xlsx)
	}
	if !strings.Contains(xlsx, `type="spreadsheet"`) {
		t.Fatalf("expected type=spreadsheet, got %s", xlsx)
	}
}

func TestEstimatePDFTokens_AndOffloadOldestPDFs(t *testing.T) {
	if got := EstimatePDFTokens(1); got != 1600 {
		t.Fatalf("1 page clamp: got %d, want 1600", got)
	}
	if got := EstimatePDFTokens(5); got != 6000 {
		t.Fatalf("5 pages: got %d, want 6000", got)
	}
	if got := EstimatePDFTokens(30); got != 24000 {
		t.Fatalf("30 pages clamp: got %d, want 24000", got)
	}

	makePDFMsg := func(id string, pages int) llm.ChatMessage {
		return llm.ChatMessage{
			Role:    llm.RoleUser,
			Content: "check " + id,
			Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: "check " + id},
				{
					Type:         llm.ContentPartDocument,
					MIMEType:     protocol.AttachmentMIMEPDF,
					Filename:     id + ".pdf",
					Data:         []byte("%PDF-1.7"),
					AttachmentID: id,
					PageCount:    pages,
					SizeBytes:    2048,
				},
			},
		}
	}

	// 3 PDFs with 10+10+10=30 pages -> no offload.
	msgs3 := []llm.ChatMessage{makePDFMsg("p1", 10), makePDFMsg("p2", 10), makePDFMsg("p3", 10)}
	if _, n := OffloadOldestPDFs(msgs3, DefaultPDFOffloadThreshold, DefaultPDFOffloadMaxPages); n != 0 {
		t.Fatalf("expected 0 offloaded for 3 PDFs / 30 pages, got %d", n)
	}

	// 4 PDFs with 5 pages each -> count >= 4 triggers oldest half-batch (4+1)/2 = 2.
	msgs4 := []llm.ChatMessage{makePDFMsg("p1", 5), makePDFMsg("p2", 5), makePDFMsg("p3", 5), makePDFMsg("p4", 5)}
	out4, n4 := OffloadOldestPDFs(msgs4, DefaultPDFOffloadThreshold, DefaultPDFOffloadMaxPages)
	if n4 != 2 {
		t.Fatalf("expected 2 offloaded for 4 PDFs, got %d", n4)
	}
	if out4[0].HasDocumentParts() || out4[1].HasDocumentParts() {
		t.Fatalf("expected oldest 2 PDFs to be offloaded")
	}
	if !strings.Contains(out4[0].CombinedText(), `status="offloaded"`) || !strings.Contains(out4[1].CombinedText(), `status="offloaded"`) {
		t.Fatalf("expected status=offloaded handles in oldest 2 messages: %q / %q", out4[0].CombinedText(), out4[1].CombinedText())
	}
	if !out4[2].HasDocumentParts() || !out4[3].HasDocumentParts() {
		t.Fatalf("expected newest 2 PDFs to stay native")
	}

	// 3 PDFs with 15+15+15=45 pages (>40) -> triggers oldest half-batch (3+1)/2 = 2.
	msgsPages := []llm.ChatMessage{makePDFMsg("a", 15), makePDFMsg("b", 15), makePDFMsg("c", 15)}
	outP, nP := OffloadOldestPDFs(msgsPages, DefaultPDFOffloadThreshold, DefaultPDFOffloadMaxPages)
	if nP != 2 {
		t.Fatalf("expected 2 offloaded for >40 pages, got %d", nP)
	}
	if outP[0].HasDocumentParts() || outP[1].HasDocumentParts() || !outP[2].HasDocumentParts() {
		t.Fatalf("unexpected offload state for >40 pages")
	}
}

func TestAssembler_V210_PDFOffload_TrackBPrompt_QuoteReanchor_AndMultiSliceHook(t *testing.T) {
	st := store.NewMemoryStore()
	router := llm.NewRouter(st, nil, nil)
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	blobStore := &stubAttachmentStorage{blobs: map[string][]byte{
		"pdf/1": []byte("%PDF-1.7 body 1"),
		"pdf/2": []byte("%PDF-1.7 body 2"),
		"pdf/3": []byte("%PDF-1.7 body 3"),
		"pdf/4": []byte("%PDF-1.7 body 4"),
		"img/1": []byte("fake-raw-img-1"),
		"img/2": []byte("fake-raw-img-2"),
	}}
	asm.SetAttachmentStorage(blobStore)

	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	bot := store.Bot{ID: "bot-v210", UserID: "user-1", Name: "Fairy"}
	model := store.Model{
		ID:              "m-anthropic",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-3-7-sonnet",
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
		SupportsVision:  true,
		SupportsTools:   true,
	}

	// 1. Empty-text message with Track B spreadsheet -> light prompt + frozen handle + NeedsAttachmentTools=true.
	u1ID := "msg-trackb-empty"
	if _, err := st.CreateAttachment(ctx, store.Attachment{
		ID:                 "att_xlsx_1",
		UserID:             "user-1",
		BotID:              bot.ID,
		MessageID:          &u1ID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "report.xlsx",
		MIMEType:           protocol.AttachmentMIMEXLSX,
		SizeBytes:          4096,
		SHA256:             "sha-xlsx",
		StorageKey:         "doc/xlsx",
		SummaryPlaceholder: "[曾发送文档：report.xlsx]",
		Status:             protocol.AttachmentStatusAttached,
	}); err != nil {
		t.Fatalf("CreateAttachment xlsx: %v", err)
	}
	u1, err := st.CreateMessage(ctx, store.Message{
		ID:      u1ID,
		UserID:  "user-1",
		BotID:   bot.ID,
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage u1: %v", err)
	}
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		UserMessage: u1,
		Timezone:    "UTC",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Assemble u1: %v", err)
	}
	if !out1.NeedsAttachmentTools {
		t.Fatalf("expected NeedsAttachmentTools=true for Track B xlsx")
	}
	u1Wire := out1.Messages[len(out1.Messages)-1].CombinedText()
	if !strings.Contains(u1Wire, `<attached_file id="att_xlsx_1" name="report.xlsx" type="spreadsheet" size="4 KB" />`) {
		t.Fatalf("missing Track B handle in u1Wire:\n%s", u1Wire)
	}
	if !strings.Contains(u1Wire, trackBAttachmentOnlyPrompt) {
		t.Fatalf("missing Track B empty-text light prompt in u1Wire:\n%s", u1Wire)
	}

	// 2. Fresh bot: 4 Track A PDFs across 4 turns -> turn 4 triggers batch offload (2 offloaded) & NeedsAttachmentTools=true (PM D3).
	botPDF := store.Bot{ID: "bot-pdf-offload", UserID: "user-1", Name: "Fairy"}
	var firstPDFMsgID string
	for i := 1; i <= 4; i++ {
		msgID := fmt.Sprintf("msg-pdf-%d", i)
		if i == 1 {
			firstPDFMsgID = msgID
		}
		attID := fmt.Sprintf("att_pdf_%d", i)
		if _, err := st.CreateAttachment(ctx, store.Attachment{
			ID:                 attID,
			UserID:             "user-1",
			BotID:              botPDF.ID,
			MessageID:          &msgID,
			Kind:               protocol.AttachmentKindDocument,
			Filename:           fmt.Sprintf("spec-%d.pdf", i),
			MIMEType:           protocol.AttachmentMIMEPDF,
			SizeBytes:          1024 * 512,
			PageCount:          intPtr(5),
			SHA256:             fmt.Sprintf("sha-pdf-%d", i),
			StorageKey:         fmt.Sprintf("pdf/%d", i),
			SummaryPlaceholder: fmt.Sprintf("[曾发送文档：spec-%d.pdf]", i),
			Status:             protocol.AttachmentStatusAttached,
		}); err != nil {
			t.Fatalf("CreateAttachment pdf %d: %v", i, err)
		}
		uMsg, err := st.CreateMessage(ctx, store.Message{
			ID:      msgID,
			UserID:  "user-1",
			BotID:   botPDF.ID,
			Seq:     int64(i*2 - 1),
			Role:    protocol.MessageRoleUser,
			Content: fmt.Sprintf("Read pdf %d", i),
			Status:  protocol.MessageStatusCompleted,
		})
		if err != nil {
			t.Fatalf("CreateMessage pdf %d: %v", i, err)
		}
		out, err := asm.Assemble(ctx, AssembleInput{
			UserID:      "user-1",
			Bot:         botPDF,
			Model:       model,
			UserMessage: uMsg,
			Timezone:    "UTC",
			Now:         now.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("Assemble pdf turn %d: %v", i, err)
		}
		if i < 4 {
			if out.OffloadedPDFCount != 0 {
				t.Fatalf("turn %d: expected 0 offloaded PDFs, got %d", i, out.OffloadedPDFCount)
			}
			if out.NeedsAttachmentTools {
				t.Fatalf("turn %d: expected NeedsAttachmentTools=false for Track-A-only PDFs", i)
			}
		} else {
			if out.OffloadedPDFCount != 2 {
				t.Fatalf("turn 4: expected 2 offloaded PDFs, got %d", out.OffloadedPDFCount)
			}
			if !out.NeedsAttachmentTools {
				t.Fatalf("turn 4: PM D3 violated — NeedsAttachmentTools MUST be true when PDFs are offloaded")
			}
			// Verify oldest 2 user messages have status="offloaded" and newest 2 remain native ContentPartDocument.
			var nativeCount, offloadedCount int
			for _, cm := range out.Messages {
				if cm.HasDocumentParts() {
					nativeCount++
				}
				if strings.Contains(cm.CombinedText(), `status="offloaded"`) {
					offloadedCount++
				}
			}
			if nativeCount != 2 || offloadedCount != 2 {
				t.Fatalf("expected 2 native + 2 offloaded PDFs, got native=%d offloaded=%d", nativeCount, offloadedCount)
			}
		}
		segID := out.SegmentID
		_, _ = st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("asst-pdf-%d", i),
			UserID:         "user-1",
			BotID:          botPDF.ID,
			TopicSegmentID: &segID,
			Seq:            int64(i * 2),
			Role:           protocol.MessageRoleAssistant,
			Content:        fmt.Sprintf("Summary %d", i),
			Status:         protocol.MessageStatusCompleted,
		})
	}

	// 3. Quoted PDF re-anchoring: quoting firstPDFMsgID re-anchors its PDF inline on turn 5.
	uQuote, err := st.CreateMessage(ctx, store.Message{
		ID:               "msg-quote-pdf",
		UserID:           "user-1",
		BotID:            botPDF.ID,
		Seq:              9,
		Role:             protocol.MessageRoleUser,
		Content:          "Re-check that first PDF",
		ReplyToMessageID: &firstPDFMsgID,
		Status:           protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage quote: %v", err)
	}
	outQuote, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         botPDF,
		Model:       model,
		UserMessage: uQuote,
		Timezone:    "UTC",
		Now:         now.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble quote: %v", err)
	}
	lastMsg := outQuote.Messages[len(outQuote.Messages)-1]
	if !lastMsg.HasDocumentParts() {
		t.Fatalf("expected quoted Track-A-eligible PDF to be re-anchored inline on current user message")
	}

	// 4. PrepareImagesFunc multi-slice hook enforces MaxMessageImageSlices = 12 cap.
	botImg := store.Bot{ID: "bot-slices", UserID: "user-1", Name: "Fairy"}
	asm.SetPrepareImagesFunc(func(raw []byte, declaredMIME string) ([]PreparedImage, error) {
		slices := make([]PreparedImage, 8)
		for i := range slices {
			slices[i] = PreparedImage{Data: []byte("slice-jpeg"), MIMEType: "image/jpeg", Width: 800, Height: 1200}
		}
		return slices, nil
	})
	imgMsgID := "msg-tall-imgs"
	for i := 1; i <= 2; i++ {
		_, _ = st.CreateAttachment(ctx, store.Attachment{
			ID:                 fmt.Sprintf("att_img_%d", i),
			UserID:             "user-1",
			BotID:              botImg.ID,
			MessageID:          &imgMsgID,
			Kind:               protocol.AttachmentKindImage,
			Filename:           fmt.Sprintf("tall-%d.png", i),
			MIMEType:           "image/png",
			SizeBytes:          1024,
			SHA256:             fmt.Sprintf("sha-img-%d", i),
			StorageKey:         fmt.Sprintf("img/%d", i),
			SummaryPlaceholder: fmt.Sprintf("[曾发送图片：tall-%d.png]", i),
			Status:             protocol.AttachmentStatusAttached,
		})
	}
	uImg, _ := st.CreateMessage(ctx, store.Message{
		ID:      imgMsgID,
		UserID:  "user-1",
		BotID:   botImg.ID,
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "Inspect tall screenshots",
		Status:  protocol.MessageStatusCompleted,
	})
	outImg, err := asm.Assemble(ctx, AssembleInput{
		UserID:                "user-1",
		Bot:                   botImg,
		Model:                 model,
		UserMessage:           uImg,
		ImageOffloadThreshold: 100, // disable offload to inspect exact per-message slice cap
		Timezone:              "UTC",
		Now:                   now,
	})
	if err != nil {
		t.Fatalf("Assemble tall images: %v", err)
	}
	imgSliceCount := 0
	for _, p := range outImg.Messages[len(outImg.Messages)-1].Parts {
		if p.Type == llm.ContentPartImage && len(p.Data) > 0 {
			imgSliceCount++
		}
	}
	if imgSliceCount != MaxMessageImageSlices {
		t.Fatalf("expected per-message slice cap %d (8+8 clamped to 12), got %d", MaxMessageImageSlices, imgSliceCount)
	}
}

func TestV210_R1_P13_TrackAPDFReplayStorageFailureEmitsHandleAndActivatesTools(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	memSvc := memory.NewService(st, nil, nil)
	attStore := &stubAttachmentStorage{blobs: map[string][]byte{
		"pdf/track-a-only.pdf": []byte("%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF\n"),
	}}
	asm := NewAssembler(st, memSvc, nil)
	asm.SetAttachmentStorage(attStore)

	bot := store.Bot{ID: "bot-p13", UserID: "user-1", Name: "Fairy"}
	model := store.Model{
		ID:              "claude-sonnet",
		Provider:        protocol.ProviderAnthropic,
		SupportsVision:  true,
		SupportsTools:   true,
		ContextWindow:   200000,
		MaxOutputTokens: 8192,
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// Turn 1: User sends ONLY a Track A small PDF -> AttachmentBlock frozen as "" (empty).
	pages := 3
	msg1ID := "msg-p13-u1"
	_, err := st.CreateAttachment(ctx, store.Attachment{
		ID:            "att_p13_pdf",
		UserID:        "user-1",
		BotID:         bot.ID,
		MessageID:     &msg1ID,
		Kind:          protocol.AttachmentKindDocument,
		Filename:      "small.pdf",
		MIMEType:      protocol.AttachmentMIMEPDF,
		SizeBytes:     2048,
		SHA256:        "sha-p13",
		StorageKey:    "pdf/track-a-only.pdf",
		PageCount:     &pages,
		Status:        protocol.AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	u1, err := st.CreateMessage(ctx, store.Message{
		ID:      msg1ID,
		UserID:  "user-1",
		BotID:   bot.ID,
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "Summarize small.pdf",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage u1: %v", err)
	}
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		UserMessage: u1,
		Timezone:    "UTC",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Assemble turn 1: %v", err)
	}
	if out1.NeedsAttachmentTools {
		t.Fatalf("turn 1 Track A PDF should not require attachment tools")
	}
	tcMap, err := st.ListMessageTurnContextsByIDs(ctx, "user-1", []string{msg1ID})
	if err != nil {
		t.Fatalf("ListMessageTurnContextsByIDs: %v", err)
	}
	if tcMap[msg1ID].AttachmentBlock != "" {
		t.Fatalf("expected empty frozen AttachmentBlock on turn 1 Track-A-only PDF, got %q", tcMap[msg1ID].AttachmentBlock)
	}

	segID := out1.SegmentID
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:             "msg-p13-a1",
		UserID:         "user-1",
		BotID:          bot.ID,
		TopicSegmentID: &segID,
		Seq:            2,
		Role:           protocol.MessageRoleAssistant,
		Content:        "Here is the summary.",
		Status:         protocol.MessageStatusCompleted,
	})

	// Turn 2: Simulate storage read failure on the historical Track A PDF.
	delete(attStore.blobs, "pdf/track-a-only.pdf")
	u2, err := st.CreateMessage(ctx, store.Message{
		ID:             "msg-p13-u2",
		UserID:         "user-1",
		BotID:          bot.ID,
		TopicSegmentID: &segID,
		Seq:            3,
		Role:           protocol.MessageRoleUser,
		Content:        "Check page 2 again",
		Status:         protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage u2: %v", err)
	}
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		UserMessage: u2,
		Timezone:    "UTC",
		Now:         now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble turn 2: %v", err)
	}
	if !out2.NeedsAttachmentTools {
		t.Fatalf("P1-3: expected NeedsAttachmentTools=true when replayed Track A PDF storage open fails")
	}
	foundHandle := false
	for _, m := range out2.Messages {
		if m.Role == llm.RoleUser && strings.Contains(m.CombinedText(), `<attached_file id="att_p13_pdf"`) {
			foundHandle = true
			break
		}
	}
	if !foundHandle {
		t.Fatalf("P1-3: expected <attached_file id=\"att_p13_pdf\" ... /> handle emitted on turn 2 replay after storage failure")
	}
}

func TestV210_R1_P23_MultiTallImagesPreserveSecondImageBottom(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	memSvc := memory.NewService(st, nil, nil)

	makeBandedTallPNG := func(w, h int) []byte {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			c := color.NRGBA{R: 0, G: 255, B: 0, A: 255}
			if y < 200 {
				c = color.NRGBA{R: 255, G: 0, B: 0, A: 255}
			} else if y >= h-200 {
				c = color.NRGBA{R: 0, G: 0, B: 255, A: 255}
			}
			for x := 0; x < w; x++ {
				img.SetNRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("png.Encode: %v", err)
		}
		return buf.Bytes()
	}

	// Dimensions stay within MaxImageDimension (8192px):
	// img1 (400x8000) -> 6 slices, img2 (400x5000) -> 4 slices, leaving remainingSlices = 2
	// for img3 (400x8000, which naturally slices into 6). With P2-3, img3 proportionally scales
	// to 2 slices covering 100% top-to-bottom so its blue bottom band is preserved.
	tall1 := makeBandedTallPNG(400, 8000)
	tall2 := makeBandedTallPNG(400, 5000)
	tall3 := makeBandedTallPNG(400, 8000)

	attStore := &stubAttachmentStorage{blobs: map[string][]byte{
		"tall/1.png": tall1,
		"tall/2.png": tall2,
		"tall/3.png": tall3,
	}}
	// Do NOT set prepareImagesFn so production PrepareImagesForLLMWithMaxSlices runs!
	asm := NewAssembler(st, memSvc, nil)
	asm.SetAttachmentStorage(attStore)
	bot := store.Bot{ID: "bot-p23", UserID: "user-1", Name: "Fairy"}
	model := store.Model{
		ID:              "gpt-4o",
		Provider:        protocol.ProviderAnthropic,
		SupportsVision:  true,
		SupportsTools:   true,
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
	}
	msgID := "msg-p23-tall3"
	rawSizes := []int64{int64(len(tall1)), int64(len(tall2)), int64(len(tall3))}
	for i := 1; i <= 3; i++ {
		_, err := st.CreateAttachment(ctx, store.Attachment{
			ID:                 fmt.Sprintf("att_p23_%d", i),
			UserID:             "user-1",
			BotID:              bot.ID,
			MessageID:          &msgID,
			Kind:               protocol.AttachmentKindImage,
			Filename:           fmt.Sprintf("tall_%d.png", i),
			MIMEType:           "image/png",
			SizeBytes:          rawSizes[i-1],
			SHA256:             fmt.Sprintf("sha-p23-%d", i),
			StorageKey:         fmt.Sprintf("tall/%d.png", i),
			SummaryPlaceholder: fmt.Sprintf("[曾发送图片：tall_%d.png]", i),
			Status:             protocol.AttachmentStatusAttached,
		})
		if err != nil {
			t.Fatalf("CreateAttachment %d: %v", i, err)
		}
	}
	uMsg, err := st.CreateMessage(ctx, store.Message{
		ID:      msgID,
		UserID:  "user-1",
		BotID:   bot.ID,
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "Inspect all tall screenshots",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:                "user-1",
		Bot:                   bot,
		Model:                 model,
		UserMessage:           uMsg,
		ImageOffloadThreshold: 100,
		Timezone:              "UTC",
		Now:                   time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	var imgParts []llm.ContentPart
	for _, p := range out.Messages[len(out.Messages)-1].Parts {
		if p.Type == llm.ContentPartImage && len(p.Data) > 0 {
			imgParts = append(imgParts, p)
		}
	}
	if len(imgParts) != MaxMessageImageSlices {
		t.Fatalf("expected exactly %d total slices (6 + 4 + 2), got %d", MaxMessageImageSlices, len(imgParts))
	}

	// Decode the very last slice (slice 2 of image 3) and confirm the bottom blue band is preserved!
	lastPart := imgParts[len(imgParts)-1]
	decoded, err := jpeg.Decode(bytes.NewReader(lastPart.Data))
	if err != nil {
		t.Fatalf("jpeg.Decode last slice: %v", err)
	}
	r, g, b, _ := decoded.At(decoded.Bounds().Dx()/2, decoded.Bounds().Dy()-4).RGBA()
	r8, g8, b8 := uint8(r>>8), uint8(g>>8), uint8(b>>8)
	if b8 < 200 || r8 > 50 || g8 > 50 {
		t.Fatalf("P2-3: final tall image bottom blue band was lost (tail dropped)! got RGB(%d,%d,%d)", r8, g8, b8)
	}
}
