package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func makeV21TestPNG(t *testing.T, w, h int, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func waitUntilV21(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestV21_AttachmentValidationAndFolderRejection(t *testing.T) {
	pngBytes := makeV21TestPNG(t, 16, 16, 40, 120, 220)

	kind, mime, err := ValidateLocalAttachment("photo.png", pngBytes)
	if err != nil || kind != protocol.AttachmentKindImage || mime != "image/png" {
		t.Fatalf("valid PNG rejected: kind=%q mime=%q err=%v", kind, mime, err)
	}

	kind, _, err = ValidateLocalAttachment("notes.md", []byte("# Hello\nMarkdown content\n"))
	if err != nil || kind != protocol.AttachmentKindDocument {
		t.Fatalf("valid markdown rejected: kind=%q err=%v", kind, err)
	}

	// Disallowed extensions (.svg, .exe, .html)
	for _, name := range []string{"bad.svg", "virus.exe", "page.html"} {
		if _, _, err := ValidateLocalAttachment(name, []byte("hello world")); err == nil {
			t.Fatalf("expected disallowed extension %s to be rejected", name)
		}
	}

	// Oversized image (>10MB)
	oversizedImg := make([]byte, protocol.MaxImageAttachmentBytes+1)
	copy(oversizedImg, pngBytes)
	if _, _, err := ValidateLocalAttachment("huge.png", oversizedImg); err == nil {
		t.Fatalf("expected >10MB image to be rejected")
	}

	// Oversized document (>20MB)
	oversizedDoc := bytes.Repeat([]byte("a"), protocol.MaxDocumentAttachmentBytes+1)
	if _, _, err := ValidateLocalAttachment("huge.txt", oversizedDoc); err == nil {
		t.Fatalf("expected >20MB document to be rejected")
	}

	// Directory drop must be rejected without recursing with exact user-friendly Chinese copy
	dir := t.TempDir()
	_, _, _, err = ValidateAndReadAttachmentPath(dir)
	if err == nil || err.Error() != FolderDropNotSupportedMessage {
		t.Fatalf("expected folder rejection %q, got %v", FolderDropNotSupportedMessage, err)
	}

	// Preview helper for empty-content pure attachment messages
	if got := BuildAttachmentPreview("", []protocol.AttachmentDTO{{Kind: protocol.AttachmentKindImage, Filename: "a.png"}}); got != "[图片]" {
		t.Fatalf("unexpected single image preview: %q", got)
	}
	if got := BuildAttachmentPreview("", []protocol.AttachmentDTO{{Kind: protocol.AttachmentKindDocument, Filename: "spec.pdf"}}); got != "[文档] spec.pdf" {
		t.Fatalf("unexpected single doc preview: %q", got)
	}
}

func TestV21_QueueLimitPureAttachmentSendAndFailedSendRetryReuse(t *testing.T) {
	pngBytes := makeV21TestPNG(t, 20, 20, 10, 180, 90)
	docBytes := []byte("Architecture notes for Fairy V2.1")

	var uploadCount atomic.Int32
	var sendAttempts atomic.Int32
	var mu sync.Mutex
	var lastSentAttachmentIDs []string
	var lastSentContent string
	var deletedIDs []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attachments"):
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			raw, _ := io.ReadAll(f)
			_ = f.Close()
			idx := uploadCount.Add(1)
			kind := protocol.AttachmentKindDocument
			mime := "text/plain"
			if strings.HasSuffix(strings.ToLower(hdr.Filename), ".png") {
				kind = protocol.AttachmentKindImage
				mime = "image/png"
			}
			id := fmt.Sprintf("att-%d", idx)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AttachmentDTO{
				ID:        id,
				BotID:     "bot-1",
				Kind:      kind,
				Filename:  hdr.Filename,
				MIMEType:  mime,
				SizeBytes: int64(len(raw)),
				Status:    protocol.AttachmentStatusPending,
				CreatedAt: time.Now().UTC(),
			}})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/attachments/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/attachments/")
			mu.Lock()
			deletedIDs = append(deletedIDs, id)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			var req protocol.SendMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			attempt := sendAttempts.Add(1)
			mu.Lock()
			lastSentAttachmentIDs = append([]string(nil), req.AttachmentIDs...)
			lastSentContent = req.Content
			mu.Unlock()
			if attempt == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"ERR_INTERNAL","message":"temporary send failure"}}`))
				return
			}
			now := time.Now().UTC()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.SendMessageResponse{
				RunID: "run-1",
				UserMessage: protocol.MessageDTO{
					ID:        "msg-u1",
					BotID:     "bot-1",
					Role:      protocol.MessageRoleUser,
					Content:   req.Content,
					Seq:       1,
					Status:    protocol.MessageStatusCompleted,
					CreatedAt: now,
					Attachments: []protocol.AttachmentDTO{
						{ID: req.AttachmentIDs[0], BotID: "bot-1", Kind: protocol.AttachmentKindImage, Filename: "shot.png", Status: protocol.AttachmentStatusAttached},
					},
				},
				AssistantMessage: protocol.MessageDTO{
					ID:        "msg-a1",
					BotID:     "bot-1",
					Role:      protocol.MessageRoleAssistant,
					Seq:       2,
					Status:    protocol.MessageStatusStreaming,
					CreatedAt: now,
				},
			}})

		case strings.Contains(r.URL.Path, "/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: run.done\ndata: {\"run_id\":\"run-1\",\"message_id\":\"msg-a1\",\"content\":\"done\",\"status\":\"completed\"}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "v21.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v21", secrets, nil)
	_ = client.SetTokens("tok-1", time.Now().Add(time.Hour), "ref-1")
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@test.local", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetActiveModelSupportsVision(true)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", Name: "Fairy"}})
	app.SetSelectedBotID("bot-1")

	ctx := context.Background()

	// Enqueue 5 items (max) -> 6th item must fail with MaxAttachmentsExceededMessage
	var localIDs []string
	for i := 0; i < protocol.MaxAttachmentsPerMessage; i++ {
		var id string
		var enqErr error
		if i == 0 {
			id, enqErr = app.EnqueueDraftAttachmentBytes(ctx, "bot-1", "shot.png", pngBytes)
		} else {
			id, enqErr = app.EnqueueDraftAttachmentBytes(ctx, "bot-1", fmt.Sprintf("doc-%d.txt", i), docBytes)
		}
		if enqErr != nil {
			t.Fatalf("enqueue %d failed: %v", i, enqErr)
		}
		localIDs = append(localIDs, id)
	}
	if _, err := app.EnqueueDraftAttachmentBytes(ctx, "bot-1", "overflow.txt", docBytes); err == nil || err.Error() != MaxAttachmentsExceededMessage {
		t.Fatalf("expected 6th attachment rejected with %q, got %v", MaxAttachmentsExceededMessage, err)
	}

	waitUntilV21(t, 3*time.Second, func() bool {
		drafts := app.DraftAttachmentsForBot("bot-1")
		return len(drafts) == 5 && !DraftHasUploading(drafts) && !DraftHasFailed(drafts)
	}, "all 5 uploads ready")

	// Remove 3 items so 2 remain, and verify remote pending DELETE is called
	for _, id := range localIDs[2:] {
		app.RemoveDraftAttachment(ctx, "bot-1", id)
	}
	waitUntilV21(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(deletedIDs) == 3
	}, "3 pending remote attachments deleted")

	beforeSendUploads := uploadCount.Load()
	firstReady := app.DraftAttachmentsForBot("bot-1")
	if len(firstReady) != 2 {
		t.Fatalf("expected 2 ready drafts remaining, got %d", len(firstReady))
	}

	// Attempt 1: pure-attachment send (content == "") fails with HTTP 500 -> drafts MUST remain intact!
	if _, err := app.SendComposerMessage(ctx, "bot-1", "", nil); err == nil {
		t.Fatalf("expected first SendComposerMessage attempt to fail")
	}
	afterFailDrafts := app.DraftAttachmentsForBot("bot-1")
	if len(afterFailDrafts) != 2 {
		t.Fatalf("drafts must be preserved after failed send for retry reuse, got %d", len(afterFailDrafts))
	}

	// Attempt 2: retry send -> reuses exact same attachment_ids with ZERO re-uploads!
	if _, err := app.SendComposerMessage(ctx, "bot-1", "", nil); err != nil {
		t.Fatalf("second SendComposerMessage retry failed: %v", err)
	}
	if uploadCount.Load() != beforeSendUploads {
		t.Fatalf("expected ZERO re-uploads on failed send retry, before=%d after=%d", beforeSendUploads, uploadCount.Load())
	}
	mu.Lock()
	gotIDs := append([]string(nil), lastSentAttachmentIDs...)
	gotContent := lastSentContent
	mu.Unlock()
	if gotContent != "" {
		t.Fatalf("expected pure-attachment empty content, got %q", gotContent)
	}
	if len(gotIDs) != 2 || gotIDs[0] != firstReady[0].DTO.ID || gotIDs[1] != firstReady[1].DTO.ID {
		t.Fatalf("expected reused attachment_ids [%s %s], got %v", firstReady[0].DTO.ID, firstReady[1].DTO.ID, gotIDs)
	}
	if len(app.DraftAttachmentsForBot("bot-1")) != 0 {
		t.Fatalf("expected draft queue cleared after successful send")
	}
}

func TestV21_NonVisionModelBlocksImageSendAndAllowsDocuments(t *testing.T) {
	pngBytes := makeV21TestPNG(t, 16, 16, 200, 80, 40)
	var sendCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attachments"):
			_ = r.ParseMultipartForm(16 << 20)
			_, hdr, _ := r.FormFile("file")
			kind := protocol.AttachmentKindDocument
			if strings.HasSuffix(hdr.Filename, ".png") {
				kind = protocol.AttachmentKindImage
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AttachmentDTO{
				ID:        "att-" + hdr.Filename,
				BotID:     "bot-1",
				Kind:      kind,
				Filename:  hdr.Filename,
				Status:    protocol.AttachmentStatusPending,
				CreatedAt: time.Now().UTC(),
			}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			sendCalls.Add(1)
			now := time.Now().UTC()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.SendMessageResponse{
				RunID:            "run-doc",
				UserMessage:      protocol.MessageDTO{ID: "u-doc", BotID: "bot-1", Role: protocol.MessageRoleUser, Seq: 1, Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-doc", BotID: "bot-1", Role: protocol.MessageRoleAssistant, Seq: 2, Status: protocol.MessageStatusStreaming, CreatedAt: now},
			}})
		case strings.Contains(r.URL.Path, "/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: run.done\ndata: {\"run_id\":\"run-doc\",\"message_id\":\"a-doc\",\"content\":\"ok\",\"status\":\"completed\"}\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "v21-vision.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-vision", secrets, nil)
	_ = client.SetTokens("tok-1", time.Now().Add(time.Hour), "ref-1")
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetActiveModelSupportsVision(true)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", Name: "Fairy"}})
	app.SetSelectedBotID("bot-1")

	ctx := context.Background()
	// Upload image while vision is enabled, then switch active model to non-vision!
	if _, err := app.EnqueueDraftAttachmentBytes(ctx, "bot-1", "chart.png", pngBytes); err != nil {
		t.Fatalf("enqueue image: %v", err)
	}
	waitUntilV21(t, 2*time.Second, func() bool {
		d := app.DraftAttachmentsForBot("bot-1")
		return len(d) == 1 && d[0].Status == DraftAttachmentReady
	}, "image uploaded")

	app.SetActiveModelSupportsVision(false)

	// Attempting to send MUST be blocked pre-send with ERR_VISION_NOT_SUPPORTED (NEVER silently drops image)
	_, err = app.SendComposerMessage(ctx, "bot-1", "Look at this", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != protocol.ErrVisionNotSupported || apiErr.Message != protocol.VisionUnsupportedMessage {
		t.Fatalf("expected ERR_VISION_NOT_SUPPORTED with %q, got %v", protocol.VisionUnsupportedMessage, err)
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP send calls when vision is unsupported, got %d", sendCalls.Load())
	}

	// Clearing image and attaching a document MUST succeed even when supports_vision == false
	app.ClearDraftAttachments("bot-1", false)
	if _, err := app.EnqueueDraftAttachmentBytes(ctx, "bot-1", "plan.md", []byte("# Plan")); err != nil {
		t.Fatalf("enqueue doc on non-vision model: %v", err)
	}
	waitUntilV21(t, 2*time.Second, func() bool {
		d := app.DraftAttachmentsForBot("bot-1")
		return len(d) == 1 && d[0].Status == DraftAttachmentReady
	}, "doc uploaded")
	if _, err := app.SendComposerMessage(ctx, "bot-1", "", nil); err != nil {
		t.Fatalf("doc-only send on non-vision model must succeed, got %v", err)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("expected 1 send call for doc-only message, got %d", sendCalls.Load())
	}
}

func TestV21_CrossAccountIsolationAndDeleteBotCacheCleanup(t *testing.T) {
	thumbA := makeV21TestPNG(t, 12, 12, 250, 50, 50)
	docA := []byte("confidential user A doc")
	var thumbRequests atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/thumbnail"):
			thumbRequests.Add(1)
			if r.Header.Get("If-None-Match") == `"etag-a"` {
				w.Header().Set("ETag", `"etag-a"`)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"etag-a"`)
			_, _ = w.Write(thumbA)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/attachments/"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(docA)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/logout"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cacheDir := filepath.Join(tmpDir, "att_cache")
	store, err := OpenLocalStore(filepath.Join(tmpDir, "iso.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-iso", secrets, nil)
	_ = client.SetTokens("tok-a", time.Now().Add(time.Hour), "ref-a")
	app := NewAppState(store, client, secrets)
	app.SetAttachmentCacheDir(cacheDir)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "user-a", Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetActiveModelSupportsVision(true)
	app.SetBots([]protocol.BotDTO{{ID: "bot-a", Name: "Bot A"}, {ID: "bot-b", Name: "Bot B"}})
	app.SetSelectedBotID("bot-a")

	imgAtt := protocol.AttachmentDTO{ID: "att-img-a", BotID: "bot-a", Kind: protocol.AttachmentKindImage, Filename: "a.png", ETag: `"etag-a"`}
	docAtt := protocol.AttachmentDTO{ID: "att-doc-a", BotID: "bot-a", Kind: protocol.AttachmentKindDocument, Filename: "secret.txt"}

	// 1. Load thumbnail & download doc to 0600 cache file for bot-a
	app.EnsureThumbnailLoaded("bot-a", imgAtt)
	waitUntilV21(t, 2*time.Second, func() bool {
		got, ok := app.GetCachedThumbnail("att-img-a")
		return ok && bytes.Equal(got, thumbA)
	}, "thumbnail cached for user-a")

	localFile, err := app.DownloadAttachmentToCacheFile(context.Background(), docAtt)
	if err != nil {
		t.Fatalf("DownloadAttachmentToCacheFile: %v", err)
	}
	info, err := os.Stat(localFile)
	if err != nil {
		t.Fatalf("stat downloaded file: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("expected 0600 private permissions on cached attachment file, got %o", info.Mode().Perm())
	}

	// 2. DeleteBot(bot-a) MUST wipe bot-a's memory thumb, SQLite thumb, and disk cache file!
	if err := app.DeleteBot(context.Background(), "bot-a"); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}
	if _, ok := app.GetCachedThumbnail("att-img-a"); ok {
		t.Fatalf("expected bot-a thumbnail evicted from memory after DeleteBot")
	}
	if _, data, _ := store.LoadAttachmentThumb("user-a", "att-img-a"); len(data) != 0 {
		t.Fatalf("expected bot-a thumbnail evicted from SQLite after DeleteBot")
	}
	if _, err := os.Stat(localFile); !os.IsNotExist(err) {
		t.Fatalf("expected bot-a disk cache file deleted after DeleteBot, stat err=%v", err)
	}

	// 3. Re-cache for bot-b, then Logout -> ALL memory, SQLite, disk caches, and vision state MUST be wiped!
	imgB := protocol.AttachmentDTO{ID: "att-img-b", BotID: "bot-b", Kind: protocol.AttachmentKindImage, Filename: "b.png"}
	docB := protocol.AttachmentDTO{ID: "att-doc-b", BotID: "bot-b", Kind: protocol.AttachmentKindDocument, Filename: "b.txt"}
	app.EnsureThumbnailLoaded("bot-b", imgB)
	waitUntilV21(t, 2*time.Second, func() bool {
		_, ok := app.GetCachedThumbnail("att-img-b")
		return ok
	}, "thumbnail cached for bot-b")
	localB, err := app.DownloadAttachmentToCacheFile(context.Background(), docB)
	if err != nil {
		t.Fatalf("DownloadAttachmentToCacheFile bot-b: %v", err)
	}

	app.Logout(context.Background(), false)

	if _, ok := app.GetCachedThumbnail("att-img-b"); ok {
		t.Fatalf("expected memory thumbnail cache cleared after Logout")
	}
	if _, data, _ := store.LoadAttachmentThumb("user-a", "att-img-b"); len(data) != 0 {
		t.Fatalf("expected SQLite thumbnail cache cleared after Logout")
	}
	if _, err := os.Stat(localB); !os.IsNotExist(err) {
		t.Fatalf("expected disk attachment cache cleared after Logout")
	}
	if app.ActiveVisionSupported() {
		t.Fatalf("expected ActiveModelSupportsVision reset to false after Logout")
	}
}
