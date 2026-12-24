package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV21CleanReactive(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV21_ComposerAttachmentsVisionGuardAndNotices(t *testing.T) {
	pngBytes := makeV47TestPNG(t, 30, 140, 220)
	docPath := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(docPath, []byte("%PDF-1.4\n%scanned"), 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}
	imgPath := filepath.Join(t.TempDir(), "chart.png")
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}

	var sendCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attachments"):
			_ = r.ParseMultipartForm(16 << 20)
			_, hdr, _ := r.FormFile("file")
			if strings.HasSuffix(hdr.Filename, ".pdf") {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AttachmentDTO{
					ID:                 "att-pdf-1",
					BotID:              "bot-1",
					Kind:               protocol.AttachmentKindDocument,
					Filename:           hdr.Filename,
					MIMEType:           "application/pdf",
					SizeBytes:          18,
					IsScannedPDF:       true,
					ParseWarning:       protocol.ScannedPDFUnreadableWarning,
					ExtractedTruncated: true,
					Status:             protocol.AttachmentStatusPending,
					CreatedAt:          time.Now().UTC(),
				}})
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AttachmentDTO{
				ID:        "att-img-1",
				BotID:     "bot-1",
				Kind:      protocol.AttachmentKindImage,
				Filename:  hdr.Filename,
				MIMEType:  "image/png",
				SizeBytes: int64(len(pngBytes)),
				Status:    protocol.AttachmentStatusPending,
				CreatedAt: time.Now().UTC(),
			}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			sendCalls.Add(1)
			now := time.Now().UTC()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.SendMessageResponse{
				RunID:            "run-1",
				UserMessage:      protocol.MessageDTO{ID: "u-1", BotID: "bot-1", Role: protocol.MessageRoleUser, Seq: 1, Status: protocol.MessageStatusCompleted, CreatedAt: now},
				AssistantMessage: protocol.MessageDTO{ID: "a-1", BotID: "bot-1", Role: protocol.MessageRoleAssistant, Seq: 2, Status: protocol.MessageStatusCompleted, CreatedAt: now},
			}})
		case strings.Contains(r.URL.Path, "/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: run.done\ndata: {\"run_id\":\"run-1\",\"message_id\":\"a-1\",\"content\":\"done\",\"status\":\"completed\"}\n\n"))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	store, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v21-ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v21-ui", secrets, nil)
	_ = client.SetTokens("tok-1", time.Now().Add(time.Hour), "ref-1")
	app := model.NewAppState(store, client, secrets)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Alice", Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetActiveModelSupportsVision(true)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.PickAttachmentFiles = func() ([]string, error) {
		return []string{imgPath, docPath}, nil
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	defer tt.Close()
	tt.Frame()

	// 1. Click left '+' attachment button -> enqueues image + PDF
	if err := tt.Click("添加附件"); err != nil {
		t.Fatalf("click 添加附件: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		d := app.DraftAttachmentsForBot("bot-1")
		if len(d) == 2 && !model.DraftHasUploading(d) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()

	// Verify pending attachment queue shows scanned PDF warning & truncated doc notice with zero technical jargon
	if !tt.HasText(protocol.ScannedPDFUnreadableWarning) {
		t.Fatalf("expected scanned PDF warning in composer, texts=%v", tt.Texts())
	}
	if !tt.HasText(protocol.DocumentTruncatedNotice) {
		t.Fatalf("expected truncated document notice in composer, texts=%v", tt.Texts())
	}

	// 2. Switch active model to non-vision -> pre-send vision warning banner appears & blocks send!
	app.SetActiveModelSupportsVision(false)
	tt.Frame()
	if !tt.HasText(protocol.VisionUnsupportedMessage) {
		t.Fatalf("expected vision unsupported banner %q, texts=%v", protocol.VisionUnsupportedMessage, tt.Texts())
	}
	// Clicking send while disabled must NOT hit backend
	_ = tt.Click("发送")
	tt.Frame()
	time.Sleep(50 * time.Millisecond)
	if sendCalls.Load() != 0 {
		t.Fatalf("expected send blocked when supports_vision=false, got %d calls", sendCalls.Load())
	}

	// 3. Remove image attachment -> vision warning clears, PDF-only pure attachment send succeeds!
	if err := tt.Click("移除附件 chart.png"); err != nil {
		t.Fatalf("click remove image: %v", err)
	}
	tt.Frame()
	if tt.HasText(protocol.VisionUnsupportedMessage) {
		t.Fatalf("vision warning must clear after removing image, texts=%v", tt.Texts())
	}
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send with PDF only: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sendCalls.Load() == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("expected pure-attachment PDF send to succeed, got %d calls", sendCalls.Load())
	}
	tt.Frame()
	assertV21CleanReactive(t, tt)
}

func TestHeadlessV21_TimelineImageGridDocCapsuleAndNativeLightbox(t *testing.T) {
	png1 := makeV47TestPNG(t, 220, 60, 60)
	png2 := makeV47TestPNG(t, 60, 200, 90)
	png3 := makeV47TestPNG(t, 60, 90, 230)
	docData := []byte("Fairy V2.1 spec document body")

	var mu sync.Mutex
	var savedPath string
	var openedPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/attachments/img-1/thumbnail", "/v1/attachments/img-1":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"e1"`)
			_, _ = w.Write(png1)
		case "/v1/attachments/img-2/thumbnail", "/v1/attachments/img-2":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"e2"`)
			_, _ = w.Write(png2)
		case "/v1/attachments/img-3/thumbnail", "/v1/attachments/img-3":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"e3"`)
			_, _ = w.Write(png3)
		case "/v1/attachments/doc-1":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(docData)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	store, err := model.OpenLocalStore(filepath.Join(tmpDir, "v21-lb.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v21-lb", secrets, nil)
	_ = client.SetTokens("tok-1", time.Now().Add(time.Hour), "ref-1")
	app := model.NewAppState(store, client, secrets)
	app.SetAttachmentCacheDir(filepath.Join(tmpDir, "cache"))
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Bob", Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetActiveModelSupportsVision(true)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	now := time.Now().UTC()
	parentID := "m-u1"
	app.Messages.Set([]protocol.MessageDTO{
		{
			ID:        parentID,
			BotID:     "bot-1",
			Role:      protocol.MessageRoleUser,
			Content:   "",
			Seq:       1,
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now,
			Attachments: []protocol.AttachmentDTO{
				{ID: "img-1", BotID: "bot-1", Kind: protocol.AttachmentKindImage, Filename: "one.png", MIMEType: "image/png", SizeBytes: int64(len(png1)), ETag: `"e1"`},
				{ID: "img-2", BotID: "bot-1", Kind: protocol.AttachmentKindImage, Filename: "two.png", MIMEType: "image/png", SizeBytes: int64(len(png2)), ETag: `"e2"`},
				{ID: "img-3", BotID: "bot-1", Kind: protocol.AttachmentKindImage, Filename: "three.png", MIMEType: "image/png", SizeBytes: int64(len(png3)), ETag: `"e3"`},
				{ID: "doc-1", BotID: "bot-1", Kind: protocol.AttachmentKindDocument, Filename: "design.md", MIMEType: "text/markdown", SizeBytes: int64(len(docData)), ExtractedTruncated: true},
			},
		},
		{
			ID:                  "m-a1",
			BotID:               "bot-1",
			Role:                protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID,
			Content:             "已收到三张图片和设计文档。",
			Seq:                 2,
			Status:              protocol.MessageStatusCompleted,
			CreatedAt:           now.Add(time.Second),
		},
	})

	saveTarget := filepath.Join(tmpDir, "saved_one.png")
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.SaveAttachmentFile = func(defaultName string) (string, error) {
		mu.Lock()
		savedPath = saveTarget
		mu.Unlock()
		return saveTarget, nil
	}
	sh.OpenLocalFile = func(p string) error {
		mu.Lock()
		openedPath = p
		mu.Unlock()
		return nil
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	defer tt.Close()
	tt.Frame()

	// Wait briefly for thumbnails to hydrate
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if _, ok := app.GetCachedThumbnail("img-1"); ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()

	// Verify document capsule & truncated doc notice in timeline
	if !tt.HasText("design.md") || !tt.HasText(protocol.DocumentTruncatedNotice) {
		t.Fatalf("expected design.md capsule & truncated notice in timeline, texts=%v", tt.Texts())
	}

	// Open document in default app -> writes 0600 cache file and invokes OpenLocalFile
	if err := tt.Click("打开文档 design.md"); err != nil {
		t.Fatalf("click open doc: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		op := openedPath
		mu.Unlock()
		if op != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotOpen := openedPath
	mu.Unlock()
	if gotOpen == "" {
		t.Fatalf("expected OpenLocalFile called for design.md")
	}

	// Click first image -> opens native Lightbox showing "one.png", "1 / 3", "100%"
	if err := tt.Click("查看大图 one.png"); err != nil {
		t.Fatalf("click image to open lightbox: %v", err)
	}
	tt.Frame()
	if !tt.HasText("1 / 3") || !tt.HasText("100%") || !tt.HasText("one.png") {
		t.Fatalf("expected lightbox open with 1 / 3 and 100%%, texts=%v", tt.Texts())
	}

	// Zoom in -> 125%
	if err := tt.Click("放大"); err != nil {
		t.Fatalf("click zoom in: %v", err)
	}
	tt.Frame()
	if !tt.HasText("125%") {
		t.Fatalf("expected zoom 125%%, texts=%v", tt.Texts())
	}

	// Next image -> "2 / 3", "two.png", zoom reset to 100%
	if err := tt.Click("下一张"); err != nil {
		t.Fatalf("click next image: %v", err)
	}
	tt.Frame()
	if !tt.HasText("2 / 3") || !tt.HasText("two.png") || !tt.HasText("100%") {
		t.Fatalf("expected lightbox on image 2 / 3, texts=%v", tt.Texts())
	}

	// Save As from Lightbox -> saves file to disk
	if err := tt.Click("另存为"); err != nil {
		t.Fatalf("click save as in lightbox: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(saveTarget); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if raw, err := os.ReadFile(saveTarget); err != nil || len(raw) == 0 {
		t.Fatalf("expected saved file at %s, err=%v", saveTarget, err)
	}
	mu.Lock()
	_ = savedPath
	mu.Unlock()

	// Close Lightbox via Escape key
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if sh.MainLightbox.open.Peek() {
		t.Fatalf("expected Lightbox closed on Escape key")
	}

	assertV21CleanReactive(t, tt)
}

func TestHeadlessV21_AdminModelModalSupportsVisionLookupAndToggle(t *testing.T) {
	var mu sync.Mutex
	var createdReq protocol.CreateModelRequest
	var gotCreate bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/lookup":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.LookupModelMetadataResponse{
				Found: true,
				Match: &protocol.ModelCatalogLookupMatch{
					CatalogProvider:       "openai",
					CatalogModelID:        "gpt-4o",
					DisplayName:           "GPT-4o",
					ContextWindow:         128000,
					MaxOutputTokens:       16384,
					SupportsTools:         true,
					SupportsCaching:       true,
					SupportsVision:        true,
					PriceInputMicros:      2500000,
					PriceOutputMicros:     10000000,
					PriceCacheReadMicros:  1250000,
					PriceCacheWriteMicros: 0,
				},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models":
			var req protocol.CreateModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			createdReq = req
			gotCreate = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AdminModelDTO{
				ModelDTO: protocol.ModelDTO{
					ID:              "m-new",
					Provider:        req.Provider,
					ProviderModelID: req.ProviderModelID,
					DisplayName:     req.DisplayName,
					SupportsVision:  req.SupportsVision,
					IsEnabled:       true,
				},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"models": []protocol.AdminModelDTO{}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"models": []protocol.ModelDTO{}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/users":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"users": []protocol.UserDTO{}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.SystemSettingsDTO{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/usage":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AdminUsageResponse{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/embedding-config":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": model.AdminEmbeddingConfigDTO{}})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	store, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v21-admin.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v21-admin", secrets, nil)
	_ = client.SetTokens("tok-admin", time.Now().Add(time.Hour), "ref-admin")
	app := model.NewAppState(store, client, secrets)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "admin-1", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-1",
				Provider:        protocol.ProviderAnthropic,
				ProviderModelID: "claude-sonnet-4",
				DisplayName:     "Claude Sonnet 4",
				SupportsVision:  true,
				IsEnabled:       true,
			},
		},
	})

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	defer tt.Close()
	tt.Frame()

	// Model list shows "支持看图" metadata for vision-capable models
	if !tt.HasText("支持看图") {
		t.Fatalf("expected 支持看图 in admin model list, texts=%v", tt.Texts())
	}

	// Open "+ 添加模型" modal
	if err := tt.Click("+ 添加模型"); err != nil {
		t.Fatalf("click + 添加模型: %v", err)
	}
	tt.Frame()

	// Type model ID and click "查询模型参数" -> auto-fills supports_vision=true in summary
	if err := tt.Click("模型 ID"); err != nil {
		t.Fatalf("focus model ID: %v", err)
	}
	tt.Type("gpt-4o")
	tt.Frame()
	if err := tt.Click("查询模型参数"); err != nil {
		t.Fatalf("click 查询模型参数: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("模型参数摘要") && tt.HasText("支持看图") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("支持看图") {
		t.Fatalf("expected models.dev lookup summary to show 支持看图, texts=%v", tt.Texts())
	}

	// Expand manual tuning -> verify "支持图片输入" toggle is visible and switchable to false
	if err := tt.Click("切换手动微调参数"); err != nil {
		t.Fatalf("click expand tuning: %v", err)
	}
	tt.Frame()
	if !tt.HasText("支持图片输入") {
		t.Fatalf("expected 支持图片输入 toggle in tuning section, texts=%v", tt.Texts())
	}
	// Scroll down inside the 480px modal ScrollView so the switch is within the visible fold
	tt.Scroll(ui.Point{X: 640, Y: 420}, 0, -500)
	tt.Frame()
	if err := tt.Click("支持图片输入"); err != nil {
		// Scroll direction can vary by platform convention; try opposite sign if needed
		tt.Scroll(ui.Point{X: 640, Y: 420}, 0, 1000)
		tt.Frame()
		if err2 := tt.Click("支持图片输入"); err2 != nil {
			t.Fatalf("toggle 支持图片输入: %v (after opposite scroll: %v)", err, err2)
		}
	}
	tt.Frame()
	if !tt.HasText("不支持看图") {
		t.Fatalf("expected summary to update to 不支持看图 after toggling switch, texts=%v", tt.Texts())
	}

	// Save model -> backend receives SupportsVision=false
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := gotCreate
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	req := createdReq
	mu.Unlock()
	if !gotCreate || req.ProviderModelID != "gpt-4o" || req.SupportsVision {
		t.Fatalf("expected POST /v1/admin/models with SupportsVision=false, got created=%v req=%+v", gotCreate, req)
	}

	tt.Frame()
	assertV21CleanReactive(t, tt)
}

func TestHeadlessV21_StandaloneWindowSharedDraftAndFolderDropWarning(t *testing.T) {
	pngBytes := makeV47TestPNG(t, 120, 90, 210)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attachments"):
			_ = r.ParseMultipartForm(16 << 20)
			_, hdr, _ := r.FormFile("file")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.AttachmentDTO{
				ID:        "att-shared-1",
				BotID:     "bot-2",
				Kind:      protocol.AttachmentKindImage,
				Filename:  hdr.Filename,
				MIMEType:  "image/png",
				SizeBytes: int64(len(pngBytes)),
				Status:    protocol.AttachmentStatusPending,
				CreatedAt: time.Now().UTC(),
			}})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	store, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v21-standalone.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v21-standalone", secrets, nil)
	_ = client.SetTokens("tok-1", time.Now().Add(time.Hour), "ref-1")
	app := model.NewAppState(store, client, secrets)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Carol", Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetActiveModelSupportsVision(true)
	app.SetBots([]protocol.BotDTO{
		{ID: "bot-1", Name: "Fairy", IsDefault: true},
		{ID: "bot-2", Name: "Designer"},
	})
	app.SetSelectedBotID("bot-1")

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	// Mount standalone single-bot window for bot-2
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderStandaloneBotView(sh, "bot-2", nil, nil, nil, nil)
	}, 760, 680)
	defer tt.Close()
	tt.Frame()

	// Enqueue an image draft for bot-2 -> standalone window immediately renders pending image tile
	if _, err := app.EnqueueDraftAttachmentBytes(t.Context(), "bot-2", "mock.png", pngBytes); err != nil {
		t.Fatalf("enqueue draft for bot-2: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		d := app.DraftAttachmentsForBot("bot-2")
		if len(d) == 1 && d[0].Status == model.DraftAttachmentReady {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if _, ok := tt.Find("待发图片 mock.png"); !ok {
		t.Fatalf("expected standalone window to show shared draft image tile for bot-2, texts=%v", tt.Texts())
	}

	// Dropping a directory path shows gentle Chinese rejection notice
	_, warn := app.EnqueueDraftAttachmentPaths(t.Context(), "bot-2", []string{t.TempDir()})
	if warn != model.FolderDropNotSupportedMessage {
		t.Fatalf("expected folder drop warning %q, got %q", model.FolderDropNotSupportedMessage, warn)
	}
	tt.Frame()
	if !tt.HasText(model.FolderDropNotSupportedMessage) {
		t.Fatalf("expected standalone window to display folder drop warning, texts=%v", tt.Texts())
	}

	assertV21CleanReactive(t, tt)
}
