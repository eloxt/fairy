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
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func strPtrRenderV211(s string) *string { return &s }

func TestHeadlessV211_MultiBubbleTimelineShimmerRetryAndDividerExemption(t *testing.T) {
	// Cross-midnight & >= 5 minutes apart within the SAME turn (u-1 -> b-1 -> b-2)
	// P2-10: Even when b-1 is >= 5m after its parent user message u-1, NO centered divider is inserted.
	loc := time.Local
	tUser := time.Date(2026, 12, 28, 23, 50, 0, 0, loc)
	tB1 := time.Date(2026, 12, 28, 23, 57, 0, 0, loc) // 7m after u-1 (same turn -> exempt!)
	tB2 := time.Date(2026, 12, 29, 0, 4, 0, 0, loc)   // 7m after b-1 & cross-midnight (same turn -> exempt!)
	tU2 := time.Date(2026, 12, 29, 0, 12, 0, 0, loc)  // 8m after b-2 -> new turn MUST have divider

	var retryHits atomic.Int32
	releaseRun := make(chan struct{})
	var closeRunOnce sync.Once
	closeRun := func() { closeRunOnce.Do(func() { close(releaseRun) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-v211-live/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			// Emit tool_start WITHOUT status first (must NOT show tool fallback), then explicit <fairy_status>.
			_, _ = w.Write([]byte("id: 1\nevent: tool_start\ndata: {\"event\":\"tool_start\",\"data\":{\"call_id\":\"c1\",\"tool_name\":\"web_search\",\"display_status\":\"禁止出现的工具兜底文案\"}}\n\n"))
			_, _ = w.Write([]byte("id: 2\nevent: status\ndata: {\"event\":\"status\",\"data\":{\"text\":\"正在核对财报关键指标\"}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-releaseRun:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte("id: 3\nevent: done\ndata: {\"event\":\"done\",\"data\":{\"messages\":[]}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages/u-2/retry":
			retryHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID:        "u-2",
					BotID:     "bot-1",
					Seq:       5,
					Role:      protocol.MessageRoleUser,
					Content:   "继续分析二季度",
					Status:    protocol.MessageStatusCompleted,
					CreatedAt: tU2,
				},
				RunID:                "run-retry-u2",
				SupersededMessageIDs: []string{"b-2-1"},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-retry-u2/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("id: 1\nevent: done\ndata: {\"event\":\"done\",\"data\":{\"messages\":[{\"id\":\"b-2-fresh\",\"bot_id\":\"bot-1\",\"seq\":7,\"role\":\"assistant\",\"content\":\"重跑后的二季度完整分析。\",\"status\":\"completed\",\"parent_user_message_id\":\"u-2\",\"run_id\":\"run-retry-u2\"}]}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()
	defer closeRun()

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.Client = model.NewClient(srv.URL, "dev-v211", model.NewMemorySecretStore(), srv.Client())
	sh.App.Client.SetTokens("tok", time.Now().Add(time.Hour), "")
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	bot := protocol.BotDTO{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "graphite", IsDefault: true}
	sh.App.SetBots([]protocol.BotDTO{bot})
	sh.App.SetSelectedBotID("bot-1")

	msgs := []protocol.MessageDTO{
		{
			ID:        "u-1",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "帮我看看这份一季度财报",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tUser,
			Attachments: []protocol.AttachmentDTO{{
				ID:           "att-1",
				Filename:     "q1-report.pdf",
				Kind:         protocol.AttachmentKindDocument,
				ParseWarning: "文档内容较长，已截取前段进行分析",
			}},
		},
		{
			ID:                  "b-1",
			BotID:               "bot-1",
			Seq:                 2,
			Role:                protocol.MessageRoleAssistant,
			Content:             "好的，我先帮你翻一下这份财报，稍等。",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: strPtrRenderV211("u-1"),
			RunID:               strPtrRenderV211("run-1"),
			BubbleIndex:         0,
			CreatedAt:           tB1,
		},
		{
			// Lazy carrier: empty Content + pending approval card -> MUST render 0 empty bubble!
			ID:                  "c-1",
			BotID:               "bot-1",
			Seq:                 3,
			Role:                protocol.MessageRoleAssistant,
			Content:             "",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: strPtrRenderV211("u-1"),
			RunID:               strPtrRenderV211("run-1"),
			IsCarrier:           true,
			CreatedAt:           tB1.Add(30 * time.Second),
			Approvals: []protocol.ToolApprovalDTO{{
				ID:         "ap-c1",
				BotID:      "bot-1",
				MessageID:  "c-1",
				HumanTitle: "导出财报摘要到 Notion",
				RiskLevel:  protocol.ToolApprovalRiskWrite,
				Status:     protocol.ToolApprovalPending,
			}},
		},
		{
			ID:                  "b-2",
			BotID:               "bot-1",
			Seq:                 4,
			Role:                protocol.MessageRoleAssistant,
			Content:             "一季度营收同比增长 18%，现金流保持健康。",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: strPtrRenderV211("u-1"),
			RunID:               strPtrRenderV211("run-1"),
			BubbleIndex:         1,
			CreatedAt:           tB2,
		},
		{
			ID:        "u-2",
			BotID:     "bot-1",
			Seq:       5,
			Role:      protocol.MessageRoleUser,
			Content:   "继续分析二季度",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: tU2,
		},
		{
			ID:                  "b-2-1",
			BotID:               "bot-1",
			Seq:                 6,
			Role:                protocol.MessageRoleAssistant,
			Content:             "收到，正在拉取二季度明细。",
			Status:              protocol.MessageStatusCompleted,
			ParentUserMessageID: strPtrRenderV211("u-2"),
			RunID:               strPtrRenderV211("run-2"),
			CreatedAt:           tU2.Add(time.Second),
		},
	}
	bs := sh.App.BotState("bot-1")
	sh.App.Messages.Set(msgs)
	bs.Messages.Set(msgs)
	sh.App.TurnFailures.Set(map[string]model.TurnFailureInfo{
		"u-2": {
			BotID:                "bot-1",
			UserMsgID:            "u-2",
			Kind:                 model.TurnFailureError,
			Message:              "后续输出中断，已保留上方消息",
			PreservedBubbleCount: 1,
			Retryable:            true,
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 1400)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Multi-bubble content & lazy carrier approval card visible; ZERO empty bubble for c-1.
	bubbleCount := 0
	for _, ai := range tt.AccessAll() {
		if ai.Name == "助手消息气泡" {
			bubbleCount++
		}
	}
	if bubbleCount != 3 { // b-1, b-2, b-2-1 (NOT c-1!)
		t.Fatalf("expected exactly 3 visible assistant bubbles (skipping empty lazy carrier c-1), got %d", bubbleCount)
	}
	if !tt.HasText("导出财报摘要到 Notion") {
		t.Fatalf("expected approval card from lazy carrier c-1 to render")
	}

	// 2. Intra-turn timestamp divider exemption: NO divider for tB1 (23:57, 7m after parent u-1) OR tB2 (00:04),
	// YES divider for tU2 (00:12).
	if tt.HasText(formatTimeSeparator(tB1)) {
		t.Fatalf("P2-10: first assistant bubble b-1 >= 5m after parent user message u-1 must NOT produce a centered timestamp divider (%q)", formatTimeSeparator(tB1))
	}
	if tt.HasText(formatTimeSeparator(tB2)) {
		t.Fatalf("intra-turn bubble b-2 must NOT produce a centered timestamp divider (%q)", formatTimeSeparator(tB2))
	}
	if !tt.HasText(formatTimeSeparator(tU2)) {
		t.Fatalf("new turn u-2 must produce a centered timestamp divider (%q), texts=%v", formatTimeSeparator(tU2), tt.Texts())
	}

	// 3. Attachment notice dedup: appears once on user attachment capsule + once on BubbleIndex==0 (b-1),
	// NEVER duplicated on lazy carrier c-1 or BubbleIndex==1 (b-2).
	noticeCount := 0
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "已截取前段进行分析") {
			noticeCount++
		}
	}
	if noticeCount != 2 {
		t.Fatalf("expected V2.10 attachment notice deduplicated to 2 (user capsule + BubbleIndex==0 only, not c-1/b-2), got %d", noticeCount)
	}

	// 4. Single group-level error retry bar below b-2-1.
	if !tt.HasText("后续输出中断，已保留上方消息") {
		t.Fatalf("expected single group-level turn failure bar")
	}

	// 5. Run-level trailing Shimmer: shows explicit <fairy_status>, NEVER tool_start fallback.
	sh.App.AttachRunStream("bot-1", "run-v211-live", "u-2", "")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("正在核对财报关键指标") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("正在核对财报关键指标") {
		t.Fatalf("expected Run-level Shimmer to render <fairy_status>, texts=%v", tt.Texts())
	}
	if tt.HasText("禁止出现的工具兜底文案") {
		t.Fatalf("AC #13 violated: tool_start fallback text appeared in UI")
	}

	// Release run -> Shimmer disappears cleanly.
	closeRun()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(40 * time.Millisecond)
		if sh.App.ActiveRunForBot("bot-1") == nil && !tt.HasText("正在核对财报关键指标") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if tt.HasText("正在核对财报关键指标") {
		t.Fatalf("expected Run-level Shimmer cleared after done")
	}

	// 6. Clicking group-level retry bar supersedes b-2-1 and appends fresh result.
	if err := tt.Click("重试"); err != nil {
		t.Fatalf("click group retry button: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if retryHits.Load() == 1 && tt.HasText("重跑后的二季度完整分析。") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if retryHits.Load() != 1 || !tt.HasText("重跑后的二季度完整分析。") || tt.HasText("收到，正在拉取二季度明细。") {
		t.Fatalf("expected group retry to supersede old bubble and show fresh result, texts=%v", tt.Texts())
	}

	// 7. Standalone window also renders multi-bubble timeline cleanly with zero reactive diagnostics.
	winFocus := ui.NewSignal(true)
	standInsp := ui.NewSignal(false)
	standTab := ui.NewSignal(InspectorTabMemory)
	standSearch := ui.NewSignal(false)
	ttStand := ui.NewTester(func() {
		renderStandaloneBotViewWithFocus(sh, "bot-1", standInsp, standTab, standSearch, winFocus, newLightboxState(), nil)
	}, 900, 1000)
	ttStand.Frame()
	if !ttStand.HasText("好的，我先帮你翻一下这份财报，稍等。") || !ttStand.HasText("一季度营收同比增长 18%，现金流保持健康。") {
		t.Fatalf("expected multi-bubble turn in standalone window, texts=%v", ttStand.Texts())
	}
	assertReactiveClean(t, tt, "V211MainTimeline")
	assertReactiveClean(t, ttStand, "V211StandaloneTimeline")
}

func TestHeadlessV211_QuickChatMultiBubbleZeroResizeAndCopyLastReply(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "graphite", IsDefault: true}})

	var copiedText atomic.Value
	sh.WriteClipboard = func(text string) { copiedText.Store(text) }

	mgr := sh.QuickChat
	mgr.BotID.Set("bot-1")
	mgr.FrontCtx.Set(quickchat.FrontContext{AppName: "Safari", AccessibilityGranted: false})
	mgr.LastQuestionText.Set("明天上海天气怎么样？")
	mgr.LastUserMsgID.Set("u-qc-1")
	mgr.Expanded.Set(true)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderQuickChatPanel(sh, mgr)
	}, 600, 540)
	tt.Frame()

	// Arrival of bubble #1 + lazy carrier card + bubble #2 inside QuickChat ScrollView (zero SetSize calls).
	bs := sh.App.BotState("bot-1")
	bs.Messages.Set([]protocol.MessageDTO{
		{ID: "u-qc-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "明天上海天气怎么样？", Status: protocol.MessageStatusCompleted},
		{ID: "b-qc-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-qc-1"), Content: "好的，我帮你查一下，稍等。", Status: protocol.MessageStatusCompleted},
		{ID: "c-qc-1", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-qc-1"), Content: "", Status: protocol.MessageStatusCompleted, Approvals: []protocol.ToolApprovalDTO{{ID: "ap-qc", Status: protocol.ToolApprovalPending, HumanTitle: "查询天气授权"}}},
		{ID: "b-qc-2", BotID: "bot-1", Seq: 4, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-qc-1"), Content: "明天上海晴，15~22°C，微风。", Status: protocol.MessageStatusCompleted},
	})
	tt.Frame()

	if !tt.HasText("好的，我帮你查一下，稍等。") || !tt.HasText("明天上海晴，15~22°C，微风。") {
		t.Fatalf("expected both QuickChat bubbles rendered, texts=%v", tt.Texts())
	}
	if !mgr.hasPendingConfirmation() {
		t.Fatalf("expected hasPendingConfirmation=true when lazy carrier holds pending approval")
	}

	// CopyLastReply MUST copy the LAST visible bubble!
	mgr.CopyLastReply()
	tt.Frame()
	if got, _ := copiedText.Load().(string); got != "明天上海晴，15~22°C，微风。" {
		t.Fatalf("CopyLastReply copied %q, want last visible bubble", got)
	}
	if !tt.HasText("✓ 已复制") {
		t.Fatalf("expected ✓ 已复制 feedback in QuickChat")
	}
	assertReactiveClean(t, tt, "V211QuickChat")
}

func TestHeadlessV211_AdminSystemPromptV56_EditorChipsValidationModalsAndConflict(t *testing.T) {
	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu             sync.Mutex
				serverVersion  int64 = 1
				serverTemplate       = prompttmpl.DefaultSystemPromptTemplate
				forceConflict        = false
				saveCalls      int
				resetCalls     int
				previewCalls   int
				lastSaveReq    protocol.UpdateAdminSystemPromptRequest
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodGet:
					mu.Lock()
					now := time.Now().UTC()
					dto := protocol.AdminSystemPromptDTO{
						Template:        serverTemplate,
						DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
						IsDefault:       serverTemplate == prompttmpl.DefaultSystemPromptTemplate,
						Version:         serverVersion,
						UpdatedByName:   "Owner",
						UpdatedAt:       &now,
						Placeholders:    prompttmpl.SupportedPlaceholders(),
						Validation:      prompttmpl.ValidateTemplate(serverTemplate),
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(dto))
				case r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodPut:
					var req protocol.UpdateAdminSystemPromptRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					if forceConflict {
						forceConflict = false
						serverVersion++
						curVer := serverVersion
						mu.Unlock()
						w.WriteHeader(http.StatusConflict)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"error": map[string]any{
								"code":    protocol.ErrConflict,
								"message": "版本冲突",
								"details": map[string]any{"current_version": curVer},
							},
						})
						return
					}
					saveCalls++
					lastSaveReq = req
					serverVersion++
					serverTemplate = req.Template
					now := time.Now().UTC()
					dto := protocol.AdminSystemPromptDTO{
						Template:        serverTemplate,
						DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
						IsDefault:       false,
						Version:         serverVersion,
						UpdatedByName:   "Owner",
						UpdatedAt:       &now,
						Placeholders:    prompttmpl.SupportedPlaceholders(),
						Validation:      prompttmpl.ValidateTemplate(serverTemplate),
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(dto))
				case r.URL.Path == "/v1/admin/system-prompt/reset" && r.Method == http.MethodPost:
					mu.Lock()
					resetCalls++
					serverVersion++
					serverTemplate = prompttmpl.DefaultSystemPromptTemplate
					now := time.Now().UTC()
					dto := protocol.AdminSystemPromptDTO{
						Template:        serverTemplate,
						DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
						IsDefault:       true,
						Version:         serverVersion,
						UpdatedByName:   "Owner",
						UpdatedAt:       &now,
						Placeholders:    prompttmpl.SupportedPlaceholders(),
						Validation:      prompttmpl.ValidateTemplate(serverTemplate),
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(dto))
				case r.URL.Path == "/v1/admin/system-prompt/preview" && r.Method == http.MethodPost:
					var req protocol.PreviewAdminSystemPromptRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					previewCalls++
					mu.Unlock()
					vars := prompttmpl.DefaultPreviewVars(time.Now(), req.BotName, req.Timezone, req.EmptyProcedural)
					rendered, _ := prompttmpl.RenderTemplate(req.Template, vars)
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.PreviewAdminSystemPromptResponse{
						Rendered:   rendered,
						RuneCount:  len([]rune(rendered)),
						EstTokens:  prompttmpl.EstimateTokens(rendered),
						SampleVars: vars,
						Validation: prompttmpl.ValidateTemplate(req.Template),
					}))
				default:
					_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
				}
			}))
			defer srv.Close()

			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			_ = sh.App.SetAppearance(themeMode)
			var copiedPreview atomic.Value
			sh.WriteClipboard = func(text string) { copiedPreview.Store(text) }
			sh.App.Client = model.NewClient(srv.URL, "dev-v211", model.NewMemorySecretStore(), srv.Client())
			sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
			sh.App.SetCurrentUser(&protocol.UserDTO{
				ID: "u-admin", Email: "admin@fairy.test", Nickname: "Owner",
				Role: protocol.RoleAdmin, Status: protocol.UserStatusActive,
			})
			sh.App.SetGate(model.GateReady)
			now := time.Now().UTC()
			sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
				Template:        prompttmpl.DefaultSystemPromptTemplate,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       true,
				Version:         1,
				UpdatedByName:   "Owner",
				UpdatedAt:       &now,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
			})
			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabSystem)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1280, 2600)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Frame()

			// 1. Decluttered header (no status pill) + meta summary + 6 placeholder chips + disabled Save/Reset when untouched default.
			for _, want := range []string{"系统提示词", "v1（已恢复默认）", "{{bot_name}}", "{{local_date}}", "{{date}}", "{{weekday}}", "{{timezone}}", "{{procedural_preferences}}"} {
				if !tt.HasText(want) {
					t.Fatalf("theme=%s missing %q, texts=%v", themeMode, want, tt.Texts())
				}
			}
			if tt.HasText("默认模板") || tt.HasText("已自定义") {
				t.Fatalf("theme=%s V2.18 must NOT render removed prompt status pill, texts=%v", themeMode, tt.Texts())
			}
			// P2-11: Save and Reset buttons MUST be disabled when default & clean & applyNow=false.
			_ = tt.Click("保存系统提示词")
			tt.Frame()
			mu.Lock()
			sc0 := saveCalls
			mu.Unlock()
			if sc0 != 0 {
				t.Fatalf("theme=%s expected Save disabled when clean & applyNow=false, got saveCalls=%d", themeMode, sc0)
			}
			_ = tt.Click("恢复默认")
			tt.Frame()
			if sh.HasBlockingModalOpen() {
				t.Fatalf("theme=%s expected Reset disabled when already default & clean", themeMode)
			}

			// 2. Preview Modal (640x620) + sample context micro-row + read-only TextArea + primary Close button.
			if err := tt.Click("预览渲染效果"); err != nil {
				t.Fatalf("click preview: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() {
				t.Fatalf("theme=%s expected HasBlockingModalOpen()=true while preview modal open", themeMode)
			}
			if !tt.HasText("实时渲染预览") || !tt.HasText("模拟无长期偏好") || !tt.HasText("示例上下文：助手「") {
				t.Fatalf("theme=%s preview modal missing expected copy, texts=%v", themeMode, tt.Texts())
			}
			if err := tt.Click("模拟无长期偏好"); err != nil {
				t.Fatalf("click empty procedural checkbox: %v", err)
			}
			tt.Frame()
			if err := tt.Click("复制预览文本"); err != nil {
				t.Fatalf("click copy preview: %v", err)
			}
			tt.Frame()
			if !tt.HasText("✓ 已复制") {
				t.Fatalf("theme=%s expected ✓ 已复制 after copying preview", themeMode)
			}
			if got, _ := copiedPreview.Load().(string); strings.Contains(got, "## Interaction & Workflow Preferences") {
				t.Fatalf("theme=%s expected empty procedural heading folded in preview, got %q", themeMode, got)
			}
			if err := tt.Click("关闭"); err != nil {
				t.Fatalf("close preview modal: %v", err)
			}
			tt.Frame()
			if sh.HasBlockingModalOpen() {
				t.Fatalf("theme=%s expected HasBlockingModalOpen()=false after closing preview", themeMode)
			}

			// 3. Click placeholder chip -> inserts token via ReplaceText and triggers dirty indicator.
			if err := tt.Click("插入占位符 {{timezone}}"); err != nil {
				t.Fatalf("click chip: %v", err)
			}
			tt.Frame()
			if !tt.HasText("未保存更改") {
				t.Fatalf("theme=%s expected dirty indicator after chip insert", themeMode)
			}

			// 4. Rollout switch (fairySwitch) toggles applyNow without inline amber banner (V2.18 declutter).
			if err := tt.Click("立即对活跃会话生效"); err != nil {
				t.Fatalf("click applyNow fairySwitch: %v", err)
			}
			tt.Frame()
			if tt.HasText("重建 Prompt Cache") {
				t.Fatalf("theme=%s V2.18 must NOT render inline amber Prompt Cache notice when switch is ON", themeMode)
			}

			// 5. Save triggers 409 conflict banner while preserving draft; "加载最新版本" refreshes version & preserves draft.
			mu.Lock()
			forceConflict = true
			mu.Unlock()
			if err := tt.Click("保存系统提示词"); err != nil {
				t.Fatalf("click save (conflict): %v", err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("加载最新版本") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !tt.HasText("加载最新版本") || !tt.HasText("当前编辑草稿已保留") {
				t.Fatalf("theme=%s expected 409 conflict banner, texts=%v", themeMode, tt.Texts())
			}
			if err := tt.Click("加载最新版本"); err != nil {
				t.Fatalf("click load latest: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("已同步最新版本 v2") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !tt.HasText("已同步最新版本 v2") {
				t.Fatalf("theme=%s expected synced latest version notice, texts=%v", themeMode, tt.Texts())
			}

			// 6. Save succeeds -> pill updates to "已自定义", version increments, and immediate-rollout success note persists across frames.
			if err := tt.Click("保存系统提示词"); err != nil {
				t.Fatalf("click save (success): %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("已保存（v3），所有活跃会话将在下一轮生效") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			tt.Frame()
			if !tt.HasText("已保存（v3），所有活跃会话将在下一轮生效") {
				t.Fatalf("theme=%s expected immediate-rollout saved note to persist after flush, texts=%v", themeMode, tt.Texts())
			}
			if tt.HasText("已自定义") {
				t.Fatalf("theme=%s V2.18 must NOT render removed 已自定义 status pill after save", themeMode)
			}
			mu.Lock()
			gotApplyNow := lastSaveReq.ApplyImmediately
			mu.Unlock()
			if !gotApplyNow {
				t.Fatalf("theme=%s expected ApplyImmediately=true transmitted on save", themeMode)
			}

			// 7. Reset modal: when applyNow is ON, shows amber Prompt Cache notice; "填入编辑区预览" performs 0 API calls;
			// "恢复并立即保存" calls reset endpoint and keeps success note + （已恢复默认） meta.
			if err := tt.Click("立即对活跃会话生效"); err != nil {
				t.Fatalf("re-enable applyNow before reset modal: %v", err)
			}
			tt.Frame()
			if err := tt.Click("恢复默认"); err != nil {
				t.Fatalf("click 恢复默认: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() || !tt.HasText("恢复默认系统提示词") {
				t.Fatalf("theme=%s expected reset dialog blocking modal", themeMode)
			}
			if !tt.HasText("强制重锚定默认系统提示词并重建 Prompt Cache") {
				t.Fatalf("theme=%s expected amber Prompt Cache notice inside reset modal when applyNow=true, texts=%v", themeMode, tt.Texts())
			}
			if err := tt.Click("填入编辑区预览"); err != nil {
				t.Fatalf("click 填入编辑区预览: %v", err)
			}
			tt.Frame()
			mu.Lock()
			rcAfterFill := resetCalls
			mu.Unlock()
			if rcAfterFill != 0 {
				t.Fatalf("theme=%s 填入编辑区预览 must NOT call reset API, got %d", themeMode, rcAfterFill)
			}

			if err := tt.Click("恢复默认"); err != nil {
				t.Fatalf("re-open reset modal: %v", err)
			}
			tt.Frame()
			if err := tt.Click("恢复并立即保存"); err != nil {
				t.Fatalf("click 恢复并立即保存: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("已恢复默认（v4）") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			tt.Frame()
			if !tt.HasText("已恢复默认（v4）") || !tt.HasText("v4（已恢复默认）") {
				t.Fatalf("theme=%s expected reset saved note and （已恢复默认） meta to persist, texts=%v", themeMode, tt.Texts())
			}
			if tt.HasText("默认模板") {
				t.Fatalf("theme=%s V2.18 must NOT render removed 默认模板 pill after reset", themeMode)
			}

			// 8. Pure highlight mapping check (valid placeholder + syntax error + CRLF offset mapping).
			crlfRaw := "Hi {{bot_name}}\r\nBad {{current_time}} and ｛｛date｝｝"
			val := prompttmpl.ValidateTemplate(crlfRaw)
			ranges := mapPromptHighlightsToTextRanges(crlfRaw, val.Highlights)
			if len(ranges) != 3 {
				t.Fatalf("expected 3 text ranges (1 valid + 2 errors), got %d", len(ranges))
			}
			rawRunes := []rune(crlfRaw)
			if string(rawRunes[ranges[0].Start:ranges[0].End]) != "{{bot_name}}" {
				t.Fatalf("valid range slice = %q", string(rawRunes[ranges[0].Start:ranges[0].End]))
			}
			if string(rawRunes[ranges[1].Start:ranges[1].End]) != "{{current_time}}" {
				t.Fatalf("error range 1 slice = %q", string(rawRunes[ranges[1].Start:ranges[1].End]))
			}
			if string(rawRunes[ranges[2].Start:ranges[2].End]) != "｛｛date｝｝" {
				t.Fatalf("error range 2 slice = %q", string(rawRunes[ranges[2].Start:ranges[2].End]))
			}

			assertReactiveClean(t, tt, "V211AdminSystemPrompt-"+themeMode)
		})
	}
}

func TestHeadlessV211_AdminSystemPrompt_BlockerOver32kAndSoftWarningModal(t *testing.T) {
	var saveCount atomic.Int32
	saveStarted := make(chan struct{}, 1)
	releaseSave := make(chan struct{})
	var closeSaveOnce sync.Once
	closeSave := func() { closeSaveOnce.Do(func() { close(releaseSave) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodPut {
			saveCount.Add(1)
			select {
			case saveStarted <- struct{}{}:
			default:
			}
			<-releaseSave
			var req protocol.UpdateAdminSystemPromptRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminSystemPromptDTO{
				Template:        req.Template,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       false,
				Version:         2,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(req.Template),
			}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()
	defer closeSave()

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.Client = model.NewClient(srv.URL, "dev-v211", model.NewMemorySecretStore(), srv.Client())
	sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-admin", Email: "a@fairy.test", Nickname: "Owner", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)

	// Start with >32,000 runes to verify ZERO MaxLength truncation & disabled Save.
	over32k := strings.Repeat("a", prompttmpl.MaxTemplateRunes+5)
	sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
		Template:        over32k,
		DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:       false,
		Version:         1,
		Placeholders:    prompttmpl.SupportedPlaceholders(),
		Validation:      prompttmpl.ValidateTemplate(over32k),
	})
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 1400)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	if !tt.HasText("32,005 / 32,000") {
		t.Fatalf("expected full >32k rune count without truncation, texts=%v", tt.Texts())
	}
	if !tt.HasText("发现 1 项校验错误") {
		t.Fatalf("expected blocker summary for >32k template, texts=%v", tt.Texts())
	}

	// Switch to soft-warning-only template (missing <fairy_status> etc.), edit draft via chip so Save is enabled:
	// Save opens warning AlertDialog, and while request is in flight button displays "保存中…"!
	softOnly := "You are {{bot_name}} on {{local_date}}. Use send_message."
	sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
		Template:        softOnly,
		DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:       false,
		Version:         1,
		Placeholders:    prompttmpl.SupportedPlaceholders(),
		Validation:      prompttmpl.ValidateTemplate(softOnly),
	})
	tt.Frame()
	if !tt.HasText("缺少 <fairy_status>") {
		t.Fatalf("expected soft warning banner, texts=%v", tt.Texts())
	}
	if err := tt.Click("插入占位符 {{timezone}}"); err != nil {
		t.Fatalf("dirty draft with chip: %v", err)
	}
	tt.Frame()
	if err := tt.Click("保存系统提示词"); err != nil {
		t.Fatalf("click save with soft warnings: %v", err)
	}
	tt.Frame()
	if !sh.HasBlockingModalOpen() || !tt.HasText("缺少关键协议标记，确认继续保存吗？") {
		t.Fatalf("expected soft-warning confirmation AlertDialog, texts=%v", tt.Texts())
	}
	if saveCount.Load() != 0 {
		t.Fatalf("must not save before confirmation")
	}
	if err := tt.Click("仍然保存"); err != nil {
		t.Fatalf("click 仍然保存: %v", err)
	}
	select {
	case <-saveStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected save HTTP request to start")
	}
	tt.Frame()
	if !tt.HasText("保存中…") {
		t.Fatalf("P2-11: expected Save button label to show 保存中… while request in flight, texts=%v", tt.Texts())
	}
	closeSave()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if saveCount.Load() == 1 && tt.HasText("已保存（v2）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if saveCount.Load() != 1 || !tt.HasText("已保存（v2）") {
		t.Fatalf("expected save to execute and preserve saved note after soft-warning confirmation, texts=%v", tt.Texts())
	}
}

func TestHeadlessV211_ZeroClickAsyncHydrationWatchFlushGuards(t *testing.T) {
	// P1-6 regression: MyGo ui.Watch defers downstream flush() until after the outer Watch returns.
	// Verify zero-click async hydration of AdminSystemPrompt and AdminMemorySleep(Enabled=false)
	// neither marks draft dirty nor fires spurious PUT/PATCH requests, and subsequent server updates
	// plus save/reset success notes are preserved intact.
	var (
		promptPutCalls atomic.Int32
		settingsWrites atomic.Int32
	)
	now := time.Now().UTC()
	customV2 := "Custom V2 for {{bot_name}} on {{local_date}}\nUse send_message, <fairy_status>x</fairy_status>, <fairy_notification>y</fairy_notification>, <retrieved_context>z</retrieved_context>, {{procedural_preferences}}."
	customV3 := "Custom V3 for {{bot_name}} on {{local_date}}\nUse send_message, <fairy_status>x</fairy_status>, <fairy_notification>y</fairy_notification>, <retrieved_context>z</retrieved_context>, {{procedural_preferences}}."

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminSystemPromptDTO{
				Template:        customV2,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       false,
				Version:         2,
				UpdatedByName:   "Owner",
				UpdatedAt:       &now,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(customV2),
			}))
		case r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodPut:
			promptPutCalls.Add(1)
			var req protocol.UpdateAdminSystemPromptRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			// Return a normalized/trimmed template that differs slightly from draft to force draftSig.Set()
			// to schedule a deferred ui.Watch(draftSig.Get) flush after executeSave sets savedNoteSig!
			normalized := strings.TrimSpace(req.Template) + "\n# server-normalized"
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminSystemPromptDTO{
				Template:        normalized,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       false,
				Version:         4,
				UpdatedByName:   "Owner",
				UpdatedAt:       &now,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(normalized),
			}))
		case r.URL.Path == "/v1/admin/system-prompt/reset" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminSystemPromptDTO{
				Template:        prompttmpl.DefaultSystemPromptTemplate,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       true,
				Version:         5,
				UpdatedByName:   "Owner",
				UpdatedAt:       &now,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
			}))
		case r.URL.Path == "/v1/admin/settings" && (r.Method == http.MethodPatch || r.Method == http.MethodPut):
			settingsWrites.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.Client = model.NewClient(srv.URL, "dev-v211-p16", model.NewMemorySecretStore(), srv.Client())
	sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u-admin", Email: "admin@fairy.test", Nickname: "Owner",
		Role: protocol.RoleAdmin, Status: protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	// Start with AdminSystemPrompt == nil and AdminMemorySleep == nil (default switch starts true!).
	sh.App.AdminSystemPrompt.Set(nil)
	sh.App.AdminMemorySleep.Set(nil)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 2600)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Wait for zero-click async hydration of customV2 (via lazy mount fetch).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("v2 ·") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Drain extra frames so any deferred ui.Watch(draftSig.Get) flush has definitely run.
	for i := 0; i < 4; i++ {
		tt.Frame()
	}
	if tt.HasText("未保存更改") {
		t.Fatalf("P1-6: zero-click async hydration falsely marked draft dirty (未保存更改), texts=%v", tt.Texts())
	}
	if promptPutCalls.Load() != 0 {
		t.Fatalf("P1-6: zero-click async hydration fired spurious PUT requests: %d", promptPutCalls.Load())
	}

	// 2. Push a SECOND server update (v3) while user still has zero clicks -> MUST refresh cleanly!
	sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
		Template:        customV3,
		DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:       false,
		Version:         3,
		UpdatedByName:   "OtherAdmin",
		UpdatedAt:       &now,
		Placeholders:    prompttmpl.SupportedPlaceholders(),
		Validation:      prompttmpl.ValidateTemplate(customV3),
	})
	for i := 0; i < 4; i++ {
		tt.Frame()
	}
	if !tt.HasText("v3 ·") || tt.HasText("未保存更改") {
		t.Fatalf("P1-6: subsequent server hydration failed or falsely marked dirty, texts=%v", tt.Texts())
	}

	// 3. Passive hydration of AdminMemorySleep with Enabled == false MUST NOT trigger PATCH /v1/admin/settings!
	sleepOff := model.DefaultMemorySleepPolicy()
	sleepOff.Enabled = false
	sh.App.AdminMemorySleep.Set(&model.SystemSettingsV25Meta{
		MemorySleep: &sleepOff,
	})
	for i := 0; i < 5; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if got := settingsWrites.Load(); got != 0 {
		t.Fatalf("P1-6: passive hydration of memory_sleep Enabled=false fired %d spurious PATCH/PUT writes", got)
	}

	// 4. User edits via chip, saves, server returns normalized template (triggering draftSig.Set) ->
	// "已保存（v4）" MUST NOT be cleared by deferred ui.Watch(draftSig.Get) flush!
	if err := tt.Click("插入占位符 {{timezone}}"); err != nil {
		t.Fatalf("click chip: %v", err)
	}
	tt.Frame()
	if !tt.HasText("未保存更改") {
		t.Fatalf("expected dirty indicator after real user edit")
	}
	if err := tt.Click("保存系统提示词"); err != nil {
		t.Fatalf("click save: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已保存（v4）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for i := 0; i < 4; i++ {
		tt.Frame()
	}
	if !tt.HasText("已保存（v4）") {
		t.Fatalf("P1-6: saved feedback was wiped by deferred ui.Watch flush after normalized template sync, texts=%v", tt.Texts())
	}
	if tt.HasText("未保存更改") {
		t.Fatalf("P1-6: draft falsely remained dirty after save sync, texts=%v", tt.Texts())
	}

	// 5. Reset default -> "已恢复默认（v5）" MUST NOT be cleared by deferred ui.Watch flush!
	if err := tt.Click("恢复默认"); err != nil {
		t.Fatalf("click 恢复默认: %v", err)
	}
	tt.Frame()
	if err := tt.Click("恢复并立即保存"); err != nil {
		t.Fatalf("click 恢复并立即保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已恢复默认（v5）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for i := 0; i < 4; i++ {
		tt.Frame()
	}
	if !tt.HasText("已恢复默认（v5）") {
		t.Fatalf("P1-6: reset feedback was wiped by deferred ui.Watch flush, texts=%v", tt.Texts())
	}
	if tt.HasText("未保存更改") {
		t.Fatalf("P1-6: draft falsely remained dirty after reset sync, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt, "V211ZeroClickAsyncHydration")
}

func TestHeadlessV211_ExportVisualScreenshots(t *testing.T) {
	shotDir := strings.TrimSpace(os.Getenv("FAIRY_EXPORT_V211_SHOTS_DIR"))
	if shotDir == "" {
		t.Skip("set FAIRY_EXPORT_V211_SHOTS_DIR to export V2.11 visual inspection screenshots")
	}
	if err := os.MkdirAll(shotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", shotDir, err)
	}

	now := time.Now()

	// 1. 01-multibubble-light.png (Light chat multi-bubble + live <fairy_status> Shimmer)
	{
		sh := newTestShell(t)
		sh.PlatformOS = "darwin"
		_ = sh.App.SetAppearance("light")
		sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "zane@fairy.test", Nickname: "Zane", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
		sh.App.SetGate(model.GateReady)
		bot := protocol.BotDTO{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "graphite", IsDefault: true}
		sh.App.SetBots([]protocol.BotDTO{bot})
		sh.App.SetSelectedBotID("bot-1")
		msgs := []protocol.MessageDTO{
			{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "帮我查一下明天上海天气，顺便核对下午的日程。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-2 * time.Minute)},
			{ID: "b-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-1"), RunID: strPtrRenderV211("run-shot-1"), Content: "好的，我先帮你查一下天气并核对明天的日程，稍等。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-110 * time.Second)},
			{ID: "b-2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-1"), RunID: strPtrRenderV211("run-shot-1"), Content: "天气已查到：明天上海**晴转多云，14~22°C**，早晚微凉建议带一件薄外套。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-100 * time.Second)},
		}
		sh.App.Messages.Set(msgs)
		sh.App.BotState("bot-1").Messages.Set(msgs)

		var uiCtx *ui.Context
		tt := ui.NewTester(func() {
			if uiCtx == nil {
				uiCtx = ui.Current()
				sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
			}
			renderRootView(sh)
		}, 1180, 760)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		run := sh.App.AttachRunStream("bot-1", "run-shot-1", "u-1", "")
		run.ApplyServerStatus("正在核对明天下午的日程冲突", func(fn func()) { fn() })
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		saveVisualShotIfRequested(t, shotDir, "01-multibubble-light.png", tt.Image())
	}

	// 2. 02-multibubble-retry-dark.png (Dark chat multi-bubble + single group-level error retry bar)
	{
		sh := newTestShell(t)
		sh.PlatformOS = "darwin"
		_ = sh.App.SetAppearance("dark")
		sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "zane@fairy.test", Nickname: "Zane", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
		sh.App.SetGate(model.GateReady)
		bot := protocol.BotDTO{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "graphite", IsDefault: true}
		sh.App.SetBots([]protocol.BotDTO{bot})
		sh.App.SetSelectedBotID("bot-1")
		msgs := []protocol.MessageDTO{
			{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "整理一份本月全站性能巡检报告并附带优化建议。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-3 * time.Minute)},
			{ID: "b-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-1"), RunID: strPtrRenderV211("run-shot-2"), Content: "收到，我先帮你汇总本月接口耗时和缓存命中数据，稍等。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-170 * time.Second)},
			{ID: "b-2", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleAssistant, ParentUserMessageID: strPtrRenderV211("u-1"), RunID: strPtrRenderV211("run-shot-2"), Content: "核心指标已完成采样：P95 延迟 **142ms**，Prompt KV Cache 命中率 **91.4%**。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-150 * time.Second)},
		}
		sh.App.Messages.Set(msgs)
		sh.App.BotState("bot-1").Messages.Set(msgs)
		sh.App.TurnFailures.Set(map[string]model.TurnFailureInfo{
			"u-1": {
				BotID:                "bot-1",
				UserMsgID:            "u-1",
				Kind:                 model.TurnFailureError,
				Message:              "后续输出被模型长度限制截断，已保留上方 2 条消息",
				PreservedBubbleCount: 2,
				Retryable:            true,
			},
		})

		var uiCtx *ui.Context
		tt := ui.NewTester(func() {
			if uiCtx == nil {
				uiCtx = ui.Current()
				sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
			}
			renderRootView(sh)
		}, 1180, 760)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		saveVisualShotIfRequested(t, shotDir, "02-multibubble-retry-dark.png", tt.Image())
	}

	// 3 & 4. 03-admin-sysprompt-light.png & 04-admin-sysprompt-dark.png
	for _, tc := range []struct {
		mode     string
		filename string
		toggleOn bool
	}{
		{"light", "03-admin-sysprompt-light.png", false},
		{"dark", "04-admin-sysprompt-dark.png", true},
	} {
		sh := newTestShell(t)
		sh.PlatformOS = "darwin"
		_ = sh.App.SetAppearance(tc.mode)
		sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u-admin", Email: "admin@fairy.test", Nickname: "Owner", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
		sh.App.SetGate(model.GateReady)
		updatedAt := now.Add(-18 * time.Minute)
		sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
			Template:        prompttmpl.DefaultSystemPromptTemplate,
			DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
			IsDefault:       !tc.toggleOn,
			Version:         3,
			UpdatedByName:   "Owner",
			UpdatedAt:       &updatedAt,
			Placeholders:    prompttmpl.SupportedPlaceholders(),
			Validation:      prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
		})
		sh.ActiveRoute.Set(RouteAdmin)
		sh.AdminTab.Set(AdminTabSystem)

		var uiCtx *ui.Context
		tt := ui.NewTester(func() {
			if uiCtx == nil {
				uiCtx = ui.Current()
				sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
			}
			renderRootView(sh)
		}, 1220, 920)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		tt.Frame()
		if tc.toggleOn {
			_ = tt.Click("立即对活跃会话生效")
			tt.Frame()
		}
		tt.Advance(250 * time.Millisecond)
		saveVisualShotIfRequested(t, shotDir, tc.filename, tt.Image())
	}

	for _, name := range []string{
		"01-multibubble-light.png",
		"02-multibubble-retry-dark.png",
		"03-admin-sysprompt-light.png",
		"04-admin-sysprompt-dark.png",
	} {
		if _, err := os.Stat(filepath.Join(shotDir, name)); err != nil {
			t.Fatalf("missing exported screenshot %s: %v", name, err)
		}
	}
}

func TestHeadlessV211_AdminSystemPromptUpgrade_ResetButtonEnabledWhenTemplateDiffers(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "owner-1", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)

	legacyTmpl := "你是 {{bot_name}}，旧版默认系统提示词。send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"
	updatedAt := time.Now().UTC().Add(-time.Hour)
	sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
		Template:        legacyTmpl,
		DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:       false, // P1-1: server computes normalized == defTmpl -> false after default upgrade
		Version:         1,
		UpdatedByName:   "Owner",
		UpdatedAt:       &updatedAt,
		Placeholders:    prompttmpl.SupportedPlaceholders(),
		Validation:      prompttmpl.ValidateTemplate(legacyTmpl),
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1280, 960)
	tt.Frame()

	if err := tt.Click("恢复默认"); err != nil {
		t.Fatalf("click 恢复默认: %v", err)
	}
	tt.Frame()
	if !sh.HasBlockingModalOpen() || !tt.HasText("恢复默认系统提示词") {
		t.Fatalf("P1-1: expected 恢复默认 button enabled when IsDefault=false and Template!=DefaultTemplate, modalOpen=%v texts=%v", sh.HasBlockingModalOpen(), tt.Texts())
	}
}
