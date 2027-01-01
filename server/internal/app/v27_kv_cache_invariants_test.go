package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/connector"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

// v27CapturedCall holds a deep snapshot of one main-loop LLM StreamRequest along with canonical SHA-256 hashes.
type v27CapturedCall struct {
	Tag          string
	Req          llm.StreamRequest
	ToolsHash    string
	SystemHash   string
	MessageHash  []string
	InlineImages int
}

func v27SHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func v27HashTools(tools []llm.ToolDefinition) string {
	raw, _ := json.Marshal(tools)
	return v27SHA256Bytes(raw)
}

func v27HashChatMessage(m llm.ChatMessage) (string, int) {
	imgCount := 0
	payload := map[string]any{
		"role":    m.Role,
		"content": m.Content,
	}
	if len(m.Parts) > 0 {
		parts := make([]map[string]any, 0, len(m.Parts))
		for _, p := range m.Parts {
			if p.Type == llm.ContentPartImage {
				if len(p.Data) > 0 {
					imgCount++
				}
				parts = append(parts, map[string]any{
					"type": p.Type,
					"mime": p.MIMEType,
					"sha":  v27SHA256Bytes(p.Data),
					"len":  len(p.Data),
				})
			} else {
				parts = append(parts, map[string]any{
					"type": p.Type,
					"text": p.Text,
				})
			}
		}
		payload["parts"] = parts
	}
	if len(m.ToolCalls) > 0 {
		tcs := make([]map[string]any, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			tcs = append(tcs, map[string]any{
				"id":   tc.ID,
				"name": tc.Name,
				"args": string(tc.Arguments),
			})
		}
		payload["tool_calls"] = tcs
	}
	if m.ToolResult != nil {
		tr := map[string]any{
			"call_id":  m.ToolResult.CallID,
			"name":     m.ToolResult.Name,
			"content":  m.ToolResult.Content,
			"is_error": m.ToolResult.IsError,
		}
		if len(m.ToolResult.Images) > 0 {
			imgs := make([]map[string]any, 0, len(m.ToolResult.Images))
			for _, img := range m.ToolResult.Images {
				if img.Type == llm.ContentPartImage && len(img.Data) > 0 {
					imgCount++
				}
				imgs = append(imgs, map[string]any{
					"type": img.Type,
					"mime": img.MIMEType,
					"sha":  v27SHA256Bytes(img.Data),
					"len":  len(img.Data),
				})
			}
			tr["images"] = imgs
		}
		payload["tool_result"] = tr
	}
	raw, _ := json.Marshal(payload)
	return v27SHA256Bytes(raw), imgCount
}

func v27CaptureRequest(tag string, req llm.StreamRequest) v27CapturedCall {
	msgHashes := make([]string, len(req.Messages))
	totalImgs := 0
	for i, m := range req.Messages {
		h, imgs := v27HashChatMessage(m)
		msgHashes[i] = h
		totalImgs += imgs
	}
	return v27CapturedCall{
		Tag:          tag,
		Req:          req,
		ToolsHash:    v27HashTools(req.Tools),
		SystemHash:   v27SHA256Bytes([]byte(req.SystemPrefix)),
		MessageHash:  msgHashes,
		InlineImages: totalImgs,
	}
}

func v27AssertPrefixIdentical(t *testing.T, prev, curr v27CapturedCall, prefixMsgCount int, label string) {
	t.Helper()
	if prev.ToolsHash != curr.ToolsHash {
		t.Fatalf("%s: ToolsHash diverged (prev=%s curr=%s, prevLen=%d currLen=%d)",
			label, prev.ToolsHash[:16], curr.ToolsHash[:16], len(prev.Req.Tools), len(curr.Req.Tools))
	}
	if prev.SystemHash != curr.SystemHash {
		t.Fatalf("%s: SystemHash diverged (prev=%s curr=%s)", label, prev.SystemHash[:16], curr.SystemHash[:16])
	}
	if curr.Req.SystemDynamic != "" {
		t.Fatalf("%s: expected empty SystemDynamic, got %q", label, curr.Req.SystemDynamic)
	}
	if len(curr.MessageHash) < prefixMsgCount {
		t.Fatalf("%s: current messages len=%d < expected prefix len=%d", label, len(curr.MessageHash), prefixMsgCount)
	}
	if len(prev.MessageHash) < prefixMsgCount {
		t.Fatalf("%s: prev messages len=%d < expected prefix len=%d", label, len(prev.MessageHash), prefixMsgCount)
	}
	for i := 0; i < prefixMsgCount; i++ {
		if prev.MessageHash[i] != curr.MessageHash[i] {
			t.Fatalf("%s: Messages[%d] byte-prefix diverged!\nPREV role=%s content=%q\nCURR role=%s content=%q",
				label, i,
				prev.Req.Messages[i].Role, prev.Req.Messages[i].CombinedText(),
				curr.Req.Messages[i].Role, curr.Req.Messages[i].CombinedText(),
			)
		}
	}
}

// v27WriteToolProvider exposes a single AlwaysLoaded write tool requiring approval so Turn 5
// can exercise the full AwaitingApproval -> Approve -> Resume -> <approval_updates> lifecycle
// without changing tools[] (proving approval_decide never flaps in/out of Core tools).
type v27WriteToolProvider struct {
	execCount atomic.Int32
}

func (p *v27WriteToolProvider) Name() string { return "demo_write" }

func (p *v27WriteToolProvider) Descriptors(_ context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	return []agent.ToolDescriptor{{
		ID:           "demo_write_note",
		Source:       agent.ToolSourceBuiltinServer,
		SourceKey:    "demo:write",
		Target:       agent.ExecutionTargetServer,
		RiskLevel:    agent.RiskL2Write,
		AlwaysLoaded: true,
		DisplayLabel: "演示写入",
		CapsuleMode:  agent.CapsuleModeApproval,
		Definition: llm.ToolDefinition{
			Name:        "demo_write_note",
			Description: "Write a note after explicit user approval.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{"type": "string"},
				},
				"required": []string{"title"},
			},
		},
	}}
}

func (p *v27WriteToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	descs := p.Descriptors(ctx, execCtx)
	out := make([]llm.ToolDefinition, len(descs))
	for i, d := range descs {
		out[i] = d.Definition
	}
	return out
}

func (p *v27WriteToolProvider) InspectTool(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	if call.Name != "demo_write_note" {
		return agent.ToolCallInspection{}
	}
	return agent.ToolCallInspection{
		Found:            true,
		SourceKey:        "demo:write",
		ServiceLabel:     "演示写入",
		DisplayStatus:    "正在写入笔记…",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "写入演示笔记",
	}
}

func (p *v27WriteToolProvider) Execute(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if call.Name != "demo_write_note" {
		return agent.ToolExecutionResult{}, fmt.Errorf("unknown tool %s", call.Name)
	}
	p.execCount.Add(1)
	return agent.ToolExecutionResult{Content: `{"ok":true,"note_id":"note_v27_1"}`}, nil
}

type v27ApprovedExecWrapper struct {
	demo     *v27WriteToolProvider
	fallback interface {
		ExecuteApprovedTool(
			ctx context.Context,
			userID string,
			botID string,
			sourceKey string,
			toolName string,
			rawArgs json.RawMessage,
			operationID string,
		) (llmContent string, humanResultSummary string, isError bool, err error)
	}
}

func (w *v27ApprovedExecWrapper) ExecuteApprovedTool(
	ctx context.Context,
	userID string,
	botID string,
	sourceKey string,
	toolName string,
	rawArgs json.RawMessage,
	operationID string,
) (string, string, bool, error) {
	if toolName == "demo_write_note" {
		w.demo.execCount.Add(1)
		return `{"ok":true,"note_id":"note_v27_1","status":"written"}`, "已写入演示笔记 note_v27_1", false, nil
	}
	return w.fallback.ExecuteApprovedTool(ctx, userID, botID, sourceKey, toolName, rawArgs, operationID)
}

// TestV27_E2E_15Turn_KVCachePrefixInvariants implements docs/arch/v2.7-context-kv-cache.md §6.1:
// a full-stack continuous 15-turn (+ post-compaction follow-up) byte-level KV cache prefix
// invariant suite exercising real Assembler + TurnExecutor + chat.Service + MemoryStore +
// AttachmentStorage + ClientToolsHub + OAuth/MCP connectors.
func TestV27_E2E_15Turn_KVCachePrefixInvariants(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	demoWrite := &v27WriteToolProvider{}

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v27-15turn-e2e-test-secret-32bytes!",
		PublicBaseURL:          "https://fairy.test.local",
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
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:         router,
		AttachmentStorage: attachment.NewMemoryAttachmentStorage(),
		ConnectorMCPSafety: &connector.MCPSafetyOverride{
			AllowInsecureHTTP:    true,
			AllowPrivateForTests: true,
		},
		LegacyEagerTools: false,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	application.ChatSvc.RegisterToolProvider(demoWrite)
	application.ChatSvc.SetApprovedToolExecutor(&v27ApprovedExecWrapper{
		demo:     demoWrite,
		fallback: application.ConnectorSvc,
	})

	// Pin deterministic clock inside Asia/Shanghai same calendar day (2026-06-15 10:00 CST = 02:00 UTC)
	// so midnight never rolls mid-test.
	fixedNow := time.Date(2026, 6, 15, 2, 0, 0, 0, time.UTC)
	application.Assembler.SetNowFunc(func() time.Time { return fixedNow })
	application.ChatSvc.SetNowFunc(func() time.Time { return fixedNow })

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

	// Configure active vision+tools+caching model (200K context window -> 128K ceiling -> 102,400 trigger).
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-20250514",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		SupportsVision:  true,
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bot := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots[0]

	// Enable client tools on bot so online/offline transitions test local-tool prefix stability.
	allowClient := true
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/bots/"+bot.ID, token, protocol.UpdateBotRequest{
		AllowClientTools: &allowClient,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable allow_client_tools status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Connect mock OAuth apps (Calendar + Mail) BEFORE Turn 1 so deferred tools exist for Turn 7 tool_search.
	oauthApps := connectV24AOAuthApps(t, env, token, up)

	// Seed Turn 1 memories: 1 global hot (BotID=nil), 1 bot hot, and 2 distinct cold memories for Turn 1 vs Turn 2 RAG.
	ctx := context.Background()
	botIDCopy := bot.ID
	if _, err := memStore.CreateMemory(ctx, store.Memory{
		UserID:  bot.UserID,
		Tier:    protocol.MemoryTierHot,
		Status:  protocol.MemoryStatusActive,
		Content: "用户偏好简洁准确的中文回答",
	}); err != nil {
		t.Fatalf("seed global hot memory: %v", err)
	}
	if _, err := memStore.CreateMemory(ctx, store.Memory{
		UserID:  bot.UserID,
		BotID:   &botIDCopy,
		Tier:    protocol.MemoryTierHot,
		Status:  protocol.MemoryStatusActive,
		Content: "当前项目代号 Goosefish",
	}); err != nil {
		t.Fatalf("seed bot hot memory: %v", err)
	}
	if _, err := memStore.CreateMemory(ctx, store.Memory{
		UserID:  bot.UserID,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "Kubernetes 集群扩容策略：节点 CPU 超过 75% 自动水平扩容",
	}); err != nil {
		t.Fatalf("seed cold memory 1: %v", err)
	}
	if _, err := memStore.CreateMemory(ctx, store.Memory{
		UserID:  bot.UserID,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "咖啡豆烘焙温度曲线：一爆后 90 秒在 205 摄氏度下豆",
	}); err != nil {
		t.Fatalf("seed cold memory 2: %v", err)
	}

	// Connect desktop client WS BEFORE Turn 1 (ClientOnline = true).
	const clientInstID = "desktop-mac-v27"
	wsConn := dialV24BClientWS(t, env.server.URL, token, clientInstID, fullClientCaps(protocol.ClientPermissionTiered))

	// Helper to send a message with Asia/Shanghai timezone + client instance header and read SSE to completion.
	sendTurn := func(content string, attIDs []string) (protocol.SendMessageResponse, []protocol.SSEEnvelope) {
		t.Helper()
		resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
			protocol.HeaderFairyTimezone:         "Asia/Shanghai",
			protocol.HeaderFairyClientInstanceID: clientInstID,
		}, protocol.SendMessageRequest{
			Content:       content,
			AttachmentIDs: attIDs,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("send message (%q) status=%d body=%s", content, resp.StatusCode, string(raw))
		}
		sr := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
		evts := readRunSSEEvents(t, env.server.URL, token, sr.RunID)
		return sr, evts
	}

	uploadPNG := func(name string, r, g, b uint8) string {
		t.Helper()
		data := makeSizedPNG(t, 32, 32, color.RGBA{R: r, G: g, B: b, A: 255})
		resp, raw := uploadAttachment(t, env.server.URL, bot.ID, token, name, "image/png", data)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("upload %s status=%d body=%s", name, resp.StatusCode, string(raw))
		}
		return decodeEnvelope[protocol.AttachmentDTO](t, raw).Data.ID
	}

	// Scripted turn-aware FakeProvider capturing every main LLM call.
	var (
		mu                sync.Mutex
		currentTurnTag    string
		turnStepCount     int
		capturedByTag     = make(map[string][]v27CapturedCall)
		compactionCalled  atomic.Int32
		turn7Step2Entered = make(chan struct{})
		turn7Step2Once    sync.Once
	)
	setTurn := func(tag string) {
		mu.Lock()
		currentTurnTag = tag
		turnStepCount = 0
		mu.Unlock()
	}
	getCalls := func(tag string) []v27CapturedCall {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]v27CapturedCall, len(capturedByTag[tag]))
		copy(cp, capturedByTag[tag])
		return cp
	}

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		// Auxiliary tool_search LLM router call (DisableThinking=true, no tools)
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			return llm.FakeStreamStep{
				Chunks: []string{`{"tool_ids":["` + oauthApps.CalListTool + `"]}`},
				Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 12},
			}
		}
		// Auxiliary synchronous Checkpoint Compaction LLM call (DisableThinking=true, no tools)
		if req.DisableThinking && len(req.Tools) == 0 {
			compactionCalled.Add(1)
			return llm.FakeStreamStep{
				Chunks: []string{"历史对话摘要：讨论了 Goosefish 预算、Kubernetes 扩容、咖啡烘焙、批准写入 demo_write_note 并处理了多张图片附件。"},
				Usage:  llm.TokenUsage{InputTokens: 400, OutputTokens: 60},
			}
		}

		mu.Lock()
		tag := currentTurnTag
		turnStepCount++
		step := turnStepCount
		capturedByTag[tag] = append(capturedByTag[tag], v27CaptureRequest(fmt.Sprintf("%s#s%d", tag, step), req))
		mu.Unlock()

		switch tag {
		case "T1":
			return llm.FakeStreamStep{
				Chunks: []string{"已收到 doc1.pdf，预算为 120000 USD，扩容阈值 75%。"},
				Usage:  llm.TokenUsage{InputTokens: 1200, OutputTokens: 40},
			}
		case "T2":
			return llm.FakeStreamStep{
				Chunks: []string{"咖啡豆一爆后 90 秒在 205℃ 下豆。"},
				Usage:  llm.TokenUsage{InputTokens: 200, CacheReadTokens: 1200, OutputTokens: 30},
			}
		case "T3":
			return llm.FakeStreamStep{
				Chunks: []string{"好的，即使桌面端暂时离线也能继续对话。"},
				Usage:  llm.TokenUsage{InputTokens: 150, CacheReadTokens: 1400, OutputTokens: 25},
			}
		case "T4":
			return llm.FakeStreamStep{
				Chunks: []string{"已同步新增的两条热记忆。"},
				Usage:  llm.TokenUsage{InputTokens: 220, CacheReadTokens: 1550, OutputTokens: 25},
			}
		case "T5":
			if step == 1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "call_t5_write",
						Name:      "demo_write_note",
						Arguments: json.RawMessage(`{"title":"Goosefish V2.7 Spec"}`),
					}},
					Usage: llm.TokenUsage{InputTokens: 180, CacheReadTokens: 1770, OutputTokens: 30},
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"演示笔记已成功写入（note_v27_1）。"},
				Usage:  llm.TokenUsage{InputTokens: 120, CacheReadTokens: 1950, OutputTokens: 28},
			}
		case "T6":
			return llm.FakeStreamStep{
				Chunks: []string{"确认已收到上轮写入审批结果与工具执行轨迹。"},
				Usage:  llm.TokenUsage{InputTokens: 200, CacheReadTokens: 2100, OutputTokens: 30},
			}
		case "T7":
			if step == 1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "call_t7_search",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"查看谷歌日历日程","scope":"connectors"}`),
					}},
					Usage: llm.TokenUsage{InputTokens: 150, CacheReadTokens: 2300, OutputTokens: 25},
				}
			}
			// Step 2: signal test to issue Stop and block until canceled.
			turn7Step2Once.Do(func() { close(turn7Step2Entered) })
			return llm.FakeStreamStep{WaitOnCancel: true}
		case "T8":
			return llm.FakeStreamStep{
				Chunks: []string{"收到 4 张图片。"},
				Usage:  llm.TokenUsage{InputTokens: 6600, CacheReadTokens: 2500, OutputTokens: 20},
			}
		case "T9":
			// Steps 1..3 call memory_search identically to trigger LoopBreaker -> Step 4 forceFinalStep (ToolChoice=="none")!
			if step <= 3 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        fmt.Sprintf("call_t9_loop_%d", step),
						Name:      "memory_search",
						Arguments: json.RawMessage(`{"query":"Goosefish"}`),
					}},
					Usage: llm.TokenUsage{InputTokens: 5000, CacheReadTokens: 9100, OutputTokens: 20},
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"收到额外 3 张图片并完成收敛回答。"},
				Usage:  llm.TokenUsage{InputTokens: 200, CacheReadTokens: 14100, OutputTokens: 25},
			}
		case "T10":
			return llm.FakeStreamStep{
				Chunks: []string{"收到第 8 张图片，已触发批量卸载。"},
				Usage:  llm.TokenUsage{InputTokens: 1800, CacheReadTokens: 14300, OutputTokens: 25},
			}
		case "T11":
			return llm.FakeStreamStep{
				Chunks: []string{"量子电动力学精细结构常数与古罗马水力学对比如下。"},
				Usage:  llm.TokenUsage{InputTokens: 1800, CacheReadTokens: 16100, OutputTokens: 30},
			}
		case "T12":
			// Report real API feedback = 36,000 >= 32K to arm 32K Long-Thread Tool Freeze on Turn 13!
			return llm.FakeStreamStep{
				Chunks: []string{"中世纪制图学与深海热液喷口生态对比如下。"},
				Usage:  llm.TokenUsage{InputTokens: 6000, CacheReadTokens: 30000, OutputTokens: 30},
			}
		case "T13":
			// Report real API feedback = 105,000 >= 102,400 triggerTokens to arm synchronous Checkpoint Compaction on Turn 14!
			return llm.FakeStreamStep{
				Chunks: []string{"已感知长对话冻结状态与新增能力概览。"},
				Usage:  llm.TokenUsage{InputTokens: 5000, CacheReadTokens: 100000, OutputTokens: 30},
			}
		case "T14":
			// Post-compaction first turn (state enters "verify" after Turn 14).
			return llm.FakeStreamStep{
				Chunks: []string{"压缩后的第一轮回答完成。"},
				Usage:  llm.TokenUsage{InputTokens: 8000, CacheReadTokens: 12000, OutputTokens: 30},
			}
		case "T15":
			// Follow-up turn post-compaction: report >= triggerTokens so PM-212 verify -> suspended transitions!
			return llm.FakeStreamStep{
				Chunks: []string{"压缩后的次轮回答完成（模拟仍超水位触发防抖熔断）。"},
				Usage:  llm.TokenUsage{InputTokens: 5000, CacheReadTokens: 105000, OutputTokens: 30},
			}
		default: // T16
			return llm.FakeStreamStep{
				Chunks: []string{"处于 suspended 防抖状态，前缀保持稳定且未重复压缩。"},
				Usage:  llm.TokenUsage{InputTokens: 1000, CacheReadTokens: 11000, OutputTokens: 25},
			}
		}
	}

	// =========================================================================
	// Turn 1: Cold start with globalHot/botHot, capabilities, doc1.pdf, Asia/Shanghai
	// =========================================================================
	pdfBytes := makeV21TextPDF("Project Goosefish Q4 budget is 120000 USD and latency target is 50ms.")
	upResp, upRaw := uploadAttachment(t, env.server.URL, bot.ID, token, "doc1.pdf", "application/pdf", pdfBytes)
	if upResp.StatusCode != http.StatusCreated {
		t.Fatalf("upload doc1.pdf status=%d body=%s", upResp.StatusCode, string(upRaw))
	}
	doc1 := decodeEnvelope[protocol.AttachmentDTO](t, upRaw).Data

	setTurn("T1")
	sr1, _ := sendTurn("请结合附件 doc1.pdf 说明 Kubernetes 集群扩容策略和预算", []string{doc1.ID})
	t1Call := getCalls("T1")[0]

	if t1Call.Req.SystemDynamic != "" {
		t.Fatalf("T1: expected SystemDynamic == \"\", got %q", t1Call.Req.SystemDynamic)
	}
	if strings.Contains(t1Call.Req.SystemPrefix, "<hot_memories>") || strings.Contains(t1Call.Req.SystemPrefix, "<available_capabilities>\n") || strings.Contains(t1Call.Req.SystemPrefix, "[Available Capabilities]") {
		t.Fatalf("T1: SystemPrefix must NOT contain injected <hot_memories> or <available_capabilities> block")
	}
	if !strings.Contains(t1Call.Req.SystemPrefix, "2026-06-15") {
		t.Fatalf("T1: expected Asia/Shanghai local date 2026-06-15 in SystemPrefix, got %q", t1Call.Req.SystemPrefix)
	}
	u1Text := t1Call.Req.Messages[0].CombinedText()
	for _, needle := range []string{"<hot_memories>", "Goosefish", "<available_capabilities>", "doc1.pdf"} {
		if !strings.Contains(u1Text, needle) {
			t.Fatalf("T1: expected %q in U_1, got: %s", needle, u1Text)
		}
	}
	tcMap, err := memStore.ListMessageTurnContextsByIDs(ctx, bot.UserID, []string{sr1.UserMessage.ID})
	if err != nil || tcMap[sr1.UserMessage.ID].MessageID == "" {
		t.Fatalf("T1: expected message_turn_contexts row for U_1, err=%v", err)
	}
	t1ToolMap := toolNames(t1Call.Req.Tools)
	for _, coreName := range []string{"approval_decide", "ask_user_question"} {
		if !t1ToolMap[coreName] {
			t.Fatalf("T1: expected %q always in Core Tools", coreName)
		}
	}
	if t1ToolMap["todo_write"] {
		t.Fatalf("T1: removed tool todo_write must NOT appear in Core Tools")
	}

	// =========================================================================
	// Turn 2: Follow-up + different cold-memory RAG (100% byte-identical prefix)
	// =========================================================================
	setTurn("T2")
	sendTurn("另外问一下咖啡豆烘焙温度曲线一般是多少度下豆？", nil)
	t2Call := getCalls("T2")[0]

	v27AssertPrefixIdentical(t, t1Call, t2Call, len(t1Call.MessageHash), "T1->T2")
	u2Text := t2Call.Req.Messages[len(t2Call.Req.Messages)-1].CombinedText()
	if strings.Contains(u2Text, "<hot_memories>") || strings.Contains(u2Text, "<available_capabilities>") {
		t.Fatalf("T2: <hot_memories> and <available_capabilities> must NOT repeat in U_2")
	}

	// =========================================================================
	// Turn 3: Desktop client goes offline (ClientOnline: true -> false)
	// =========================================================================
	_ = wsConn.Close(websocket.StatusNormalClosure, "offline for turn 3")
	// Wait briefly for hub disconnect cleanup so ClientOnline is definitely false.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rec, _ := env.app.ClientToolsHub.GetPresence(ctx, bot.UserID, clientInstID); rec == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	setTurn("T3")
	sendTurn("现在桌面端离线了，继续确认项目进度", nil)
	t3Call := getCalls("T3")[0]

	v27AssertPrefixIdentical(t, t2Call, t3Call, len(t2Call.MessageHash), "T2->T3(offline)")

	// =========================================================================
	// Turn 4: Desktop back online + 2 new hot memories added in background
	// =========================================================================
	wsConn = dialV24BClientWS(t, env.server.URL, token, clientInstID, fullClientCaps(protocol.ClientPermissionTiered))
	if _, err := memStore.CreateMemory(ctx, store.Memory{
		UserID:  bot.UserID,
		Tier:    protocol.MemoryTierHot,
		Status:  protocol.MemoryStatusActive,
		Content: "用户每周五下午 4 点参加产品评审会",
	}); err != nil {
		t.Fatalf("seed new hot memory 1: %v", err)
	}
	if _, err := memStore.CreateMemory(ctx, store.Memory{
		UserID:  bot.UserID,
		BotID:   &botIDCopy,
		Tier:    protocol.MemoryTierHot,
		Status:  protocol.MemoryStatusActive,
		Content: "Goosefish 生产区部署在新加坡集群",
	}); err != nil {
		t.Fatalf("seed new hot memory 2: %v", err)
	}

	setTurn("T4")
	sendTurn("桌面端重新上线了，继续推进", nil)
	t4Call := getCalls("T4")[0]

	v27AssertPrefixIdentical(t, t3Call, t4Call, len(t3Call.MessageHash), "T3->T4(online+2hot)")
	u4Text := t4Call.Req.Messages[len(t4Call.Req.Messages)-1].CombinedText()
	if !strings.Contains(u4Text, "<memory_update>") || !strings.Contains(u4Text, "新加坡集群") || !strings.Contains(u4Text, "产品评审会") {
		t.Fatalf("T4: expected <memory_update> delta with 2 new hot memories in U_4, got: %s", u4Text)
	}
	if strings.Contains(u4Text, "<hot_memories>") {
		t.Fatalf("T4: expected incremental <memory_update>, not full <hot_memories> repeat")
	}

	// =========================================================================
	// Turn 5: Write tool approval -> approve & execute -> resume completion
	// =========================================================================
	setTurn("T5")
	_, t5Evts := sendTurn("帮我写入一份 Goosefish V2.7 Spec 笔记", nil)
	var t5ApprovalID string
	for _, ev := range t5Evts {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			t5ApprovalID = p.Approval.ID
		}
	}
	if t5ApprovalID == "" {
		t.Fatalf("T5: expected approval_required SSE event")
	}

	appResp, appRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+t5ApprovalID+"/approve", token, nil)
	if appResp.StatusCode != http.StatusOK {
		t.Fatalf("T5: approve status=%d body=%s", appResp.StatusCode, string(appRaw))
	}
	appDec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, appRaw).Data
	if appDec.RunID == "" {
		t.Fatalf("T5: expected resumed RunID after approval")
	}
	_ = readRunSSEEvents(t, env.server.URL, token, appDec.RunID)

	t5Calls := getCalls("T5")
	if len(t5Calls) < 2 {
		t.Fatalf("T5: expected at least 2 LLM calls (pre-approval + post-approval resume), got %d", len(t5Calls))
	}
	v27AssertPrefixIdentical(t, t4Call, t5Calls[0], len(t4Call.MessageHash), "T4->T5(step1)")
	v27AssertPrefixIdentical(t, t5Calls[0], t5Calls[1], len(t5Calls[0].MessageHash), "T5(step1)->T5(resume)")

	// =========================================================================
	// Turn 6: Verify <approval_updates> in U_6 + cross-turn tool trajectory replay
	// =========================================================================
	setTurn("T6")
	sendTurn("笔记写入完成了吗？", nil)
	t6Call := getCalls("T6")[0]

	// Historical messages 0..8 (Turn 1..4 + U_5) MUST remain 100% byte-identical (A_4 never retro-mutated),
	// and ToolsHash MUST remain 100% byte-identical (approval_decide stayed in Core).
	v27AssertPrefixIdentical(t, t5Calls[0], t6Call, len(t5Calls[0].MessageHash), "T5->T6(history+tools)")
	u6Text := t6Call.Req.Messages[len(t6Call.Req.Messages)-1].CombinedText()
	if !strings.Contains(u6Text, "<approval_updates>") {
		t.Fatalf("T6: expected <approval_updates> in U_6 tail, got: %s", u6Text)
	}
	sawReplayedCall, sawReplayedResult := false, false
	for _, m := range t6Call.Req.Messages {
		for _, tc := range m.ToolCalls {
			if tc.ID == "call_t5_write" && tc.Name == "demo_write_note" {
				sawReplayedCall = true
			}
		}
		if m.ToolResult != nil && m.ToolResult.CallID == "call_t5_write" && strings.Contains(m.ToolResult.Content, "note_v27_1") {
			sawReplayedResult = true
		}
	}
	if !sawReplayedCall || !sawReplayedResult {
		t.Fatalf("T6: expected cross-turn tool trajectory replay for call_t5_write (call=%v result=%v)", sawReplayedCall, sawReplayedResult)
	}

	// =========================================================================
	// Turn 7: tool_search loads oauthApps.CalListTool, then Stop cancels Step 2
	// =========================================================================
	setTurn("T7")
	t7SendResp, t7SendRaw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyTimezone:         "Asia/Shanghai",
		protocol.HeaderFairyClientInstanceID: clientInstID,
	}, protocol.SendMessageRequest{
		Content: "帮我查一下谷歌日历今天的日程",
	})
	if t7SendResp.StatusCode != http.StatusCreated {
		t.Fatalf("T7 send status=%d body=%s", t7SendResp.StatusCode, string(t7SendRaw))
	}
	t7SR := decodeEnvelope[protocol.SendMessageResponse](t, t7SendRaw).Data

	sseDone := make(chan []protocol.SSEEnvelope, 1)
	go func() {
		sseDone <- readRunSSEEvents(t, env.server.URL, token, t7SR.RunID)
	}()

	select {
	case <-turn7Step2Entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("T7: timed out waiting for Step 2 after tool_search")
	}

	stopResp, stopRaw := env.doJSON(t, http.MethodPost, "/v1/runs/"+t7SR.RunID+"/stop", token, nil)
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("T7 stop status=%d body=%s", stopResp.StatusCode, string(stopRaw))
	}
	<-sseDone

	openSeg, err := memStore.GetOpenTopicSegment(ctx, bot.UserID, bot.ID)
	if err != nil || openSeg == nil {
		t.Fatalf("T7: expected open topic segment, err=%v", err)
	}
	segIDBeforeT11 := openSeg.ID
	foundCalLoaded := false
	for _, id := range openSeg.LoadedTools {
		if id == oauthApps.CalListTool {
			foundCalLoaded = true
			break
		}
	}
	if !foundCalLoaded {
		t.Fatalf("T7: expected %q persisted immediately to topic_segments.loaded_tools despite Stop cancel, got %v",
			oauthApps.CalListTool, openSeg.LoadedTools)
	}
	t7Calls := getCalls("T7")
	if len(t7Calls) < 2 {
		t.Fatalf("T7: expected 2 captured LLM steps, got %d", len(t7Calls))
	}
	t7Step2 := t7Calls[1]

	// =========================================================================
	// Turn 8: Verify ToolsHash matches T7 Step 2 + send 4 images (< 8 -> 0 offload)
	// =========================================================================
	imgsT8 := []string{
		uploadPNG("img1.png", 10, 20, 30),
		uploadPNG("img2.png", 40, 50, 60),
		uploadPNG("img3.png", 70, 80, 90),
		uploadPNG("img4.png", 100, 110, 120),
	}
	setTurn("T8")
	sendTurn("这是前 4 张设计稿图片", imgsT8)
	t8Call := getCalls("T8")[0]

	if t8Call.ToolsHash != t7Step2.ToolsHash {
		t.Fatalf("T8: expected ToolsHash byte-identical with T7 step 2 after Stop (t7=%s t8=%s)", t7Step2.ToolsHash[:16], t8Call.ToolsHash[:16])
	}
	if t8Call.InlineImages != 4 {
		t.Fatalf("T8: expected 4 inline images (< 8, 0 offloaded), got %d", t8Call.InlineImages)
	}

	// =========================================================================
	// Turn 9: Send 3 more images (total 7 < 8) + trigger forceFinalStep (ToolChoice=="none")
	// =========================================================================
	imgsT9 := []string{
		uploadPNG("img5.png", 130, 140, 150),
		uploadPNG("img6.png", 160, 170, 180),
		uploadPNG("img7.png", 190, 200, 210),
	}
	setTurn("T9")
	sendTurn("再发 3 张截图并检索 Goosefish", imgsT9)
	t9Calls := getCalls("T9")
	if len(t9Calls) < 4 {
		t.Fatalf("T9: expected 4 steps (3 identical calls + 1 forceFinalStep), got %d", len(t9Calls))
	}
	t9Step1 := t9Calls[0]
	t9Final := t9Calls[len(t9Calls)-1]

	v27AssertPrefixIdentical(t, t8Call, t9Step1, len(t8Call.MessageHash), "T8->T9(step1)")
	if t9Step1.InlineImages != 7 {
		t.Fatalf("T9: expected 7 inline images (< 8, 0 offloaded), got %d", t9Step1.InlineImages)
	}
	if t9Final.ToolsHash != t9Step1.ToolsHash {
		t.Fatalf("T9 forceFinalStep: ToolsHash MUST remain 100%% byte-identical (step1=%s final=%s)", t9Step1.ToolsHash[:16], t9Final.ToolsHash[:16])
	}
	if t9Final.Req.ToolChoice != "" {
		t.Fatalf("V2.11 T9 forceFinalStep in SendMessageMode: expected ToolChoice==\"\" (send_message stays callable), got %q", t9Final.Req.ToolChoice)
	}

	// =========================================================================
	// Turn 10: Send 1 more image (total 8 == at) -> single batch_image_offload (oldest 4 offloaded)
	// =========================================================================
	img8 := uploadPNG("img8.png", 220, 230, 240)
	setTurn("T10")
	sendTurn("这是第 8 张图片", []string{img8})
	t10Call := getCalls("T10")[0]

	if t10Call.ToolsHash != t9Step1.ToolsHash || t10Call.SystemHash != t9Step1.SystemHash {
		t.Fatalf("T10: ToolsHash and SystemHash must stay byte-identical on image offload")
	}
	if t10Call.InlineImages != 4 {
		t.Fatalf("T10: expected 4 remaining inline images (8 total -> oldest 4 offloaded), got %d", t10Call.InlineImages)
	}
	offloadPlaceholders := 0
	for _, m := range t10Call.Req.Messages {
		offloadPlaceholders += strings.Count(m.CombinedText(), "[Earlier image offloaded to save context:")
	}
	if offloadPlaceholders != 4 {
		t.Fatalf("T10: expected exactly 4 deterministic image offload placeholders, got %d", offloadPlaceholders)
	}

	// =========================================================================
	// Turn 11 & Turn 12: Send 2 more images (total 9, 10 < 12) + drastic topic switch
	// No image offload, no legacy 0.45 topic split, 100% byte-identical prefix!
	// =========================================================================
	img9 := uploadPNG("img9.png", 15, 25, 35)
	setTurn("T11")
	sendTurn("完全换一个毫不相干的话题：请用量子电动力学推导精细结构常数与古罗马水力学对比", []string{img9})
	t11Call := getCalls("T11")[0]

	v27AssertPrefixIdentical(t, t10Call, t11Call, len(t10Call.MessageHash), "T10->T11(img9+topicSwitch)")
	if t11Call.InlineImages != 5 {
		t.Fatalf("T11: expected 5 inline images (9 total -> still only 4 offloaded), got %d", t11Call.InlineImages)
	}

	img10 := uploadPNG("img10.png", 45, 55, 65)
	setTurn("T12")
	sendTurn("再次大幅切换主题：比较中世纪阿拉伯制图学与深海热液喷口化能合成生态", []string{img10})
	t12Call := getCalls("T12")[0]

	v27AssertPrefixIdentical(t, t11Call, t12Call, len(t11Call.MessageHash), "T11->T12(img10+topicSwitch)")
	if t12Call.InlineImages != 6 {
		t.Fatalf("T12: expected 6 inline images (10 total < 12 -> still only 4 offloaded), got %d", t12Call.InlineImages)
	}
	openSegAfterT12, _ := memStore.GetOpenTopicSegment(ctx, bot.UserID, bot.ID)
	if openSegAfterT12 == nil || openSegAfterT12.ID != segIDBeforeT11 {
		t.Fatalf("T11-T12: legacy 0.45 topic split must NOT fire; expected segment %q, got %+v", segIDBeforeT11, openSegAfterT12)
	}
	if openSegAfterT12.LastPromptInputTokens != 36000 {
		t.Fatalf("T12: expected LastPromptInputTokens == 36000 persisted, got %d", openSegAfterT12.LastPromptInputTokens)
	}

	// =========================================================================
	// Turn 13: 36,000 >= 32K freezes tools[] + add brand-new MCP server
	// =========================================================================
	mcpResp, mcpRaw := env.doJSON(t, http.MethodPost, "/v1/admin/connections/mcp-servers", token, protocol.CreateMCPServerRequest{
		Name:           "知识库 MCP",
		Description:    "团队知识库检索与发布",
		EndpointURL:    up.server.URL + "/mcp",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: true,
		AuthType:       protocol.MCPAuthNone,
		ForceReadOnly:  false,
	})
	if mcpResp.StatusCode != http.StatusCreated {
		t.Fatalf("T13 create shared mcp status=%d body=%s", mcpResp.StatusCode, string(mcpRaw))
	}
	mcpSrv := decodeEnvelope[protocol.MCPServerDTO](t, mcpRaw).Data
	testMCPResp, testMCPRaw := env.doJSON(t, http.MethodPost, "/v1/admin/connections/mcp-servers/"+mcpSrv.ID+"/test", token, nil)
	if testMCPResp.StatusCode != http.StatusOK {
		t.Fatalf("T13 test shared mcp status=%d body=%s", testMCPResp.StatusCode, string(testMCPRaw))
	}

	setTurn("T13")
	sendTurn("刚刚接入了新的知识库 MCP，确认长对话下工具列表被冻结", nil)
	t13Call := getCalls("T13")[0]

	v27AssertPrefixIdentical(t, t12Call, t13Call, len(t12Call.MessageHash), "T12->T13(32KFreeze+NewMCP)")
	u13Text := t13Call.Req.Messages[len(t13Call.Req.Messages)-1].CombinedText()
	if !strings.Contains(u13Text, "<tools_to_load>") {
		t.Fatalf("T13: expected <tools_to_load> hint in U_13 during 32K freeze, got: %s", u13Text)
	}
	if !strings.Contains(u13Text, "<available_capabilities>") || !strings.Contains(u13Text, "知识库 MCP") {
		t.Fatalf("T13: expected updated <available_capabilities> with new MCP server in U_13 tail, got: %s", u13Text)
	}

	// =========================================================================
	// Turn 14: 105,000 >= triggerTokens (102,400) -> Synchronous Checkpoint Compaction
	// =========================================================================
	setTurn("T14")
	sendTurn("继续讨论下一阶段里程碑计划", nil)
	t14Call := getCalls("T14")[0]

	if compactionCalled.Load() != 1 {
		t.Fatalf("T14: expected exactly 1 synchronous Checkpoint Compaction call, got %d", compactionCalled.Load())
	}
	segAfterT14, err := memStore.GetOpenTopicSegment(ctx, bot.UserID, bot.ID)
	if err != nil || segAfterT14 == nil {
		t.Fatalf("T14: GetOpenTopicSegment err=%v", err)
	}
	if segAfterT14.CompactedThroughSeq <= 0 || strings.TrimSpace(segAfterT14.CompactionSummary) == "" {
		t.Fatalf("T14: expected persisted CompactedThroughSeq > 0 and non-empty CompactionSummary, got seq=%d summary=%q",
			segAfterT14.CompactedThroughSeq, segAfterT14.CompactionSummary)
	}
	if segAfterT14.CompactionState != store.CompactionStateVerify {
		t.Fatalf("T14: expected CompactionState == %q after compaction, got %q", store.CompactionStateVerify, segAfterT14.CompactionState)
	}
	// Verify PM-678 turn-aligned cutpoint: compacted_through_seq must land on the last message of a dropped turn,
	// and Turn 14's prompt starts with <context_summary> + fixed ack.
	if len(t14Call.Req.Messages) < 3 || !strings.Contains(t14Call.Req.Messages[0].CombinedText(), "<context_summary>") {
		t.Fatalf("T14: expected <context_summary> at Messages[0], got %+v", t14Call.Req.Messages[0])
	}
	if t14Call.Req.Messages[1].Role != llm.RoleAssistant || t14Call.Req.Messages[1].Content != chatctx.ContextSummaryAckText {
		t.Fatalf("T14: expected fixed ContextSummaryAckText at Messages[1], got %+v", t14Call.Req.Messages[1])
	}
	// First turn post-compaction MUST re-inject <hot_memories> (all 4 hot memories, since T1 & T4 were dropped).
	// Because U_13 (which carried the updated <available_capabilities> with 知识库 MCP) was kept in the last 4 turns,
	// <available_capabilities> remains present in the compacted window and NewOnceBlocks avoids duplicating it in U_14.
	u14Text := t14Call.Req.Messages[len(t14Call.Req.Messages)-1].CombinedText()
	if !strings.Contains(u14Text, "<hot_memories>") || !strings.Contains(u14Text, "新加坡集群") || !strings.Contains(u14Text, "Goosefish") {
		t.Fatalf("T14: expected post-compaction re-injection of full <hot_memories> in U_14, got: %s", u14Text)
	}
	hasAvailCapInCompactedWindow := false
	for _, m := range t14Call.Req.Messages {
		if strings.Contains(m.CombinedText(), "<available_capabilities>") && strings.Contains(m.CombinedText(), "知识库 MCP") {
			hasAvailCapInCompactedWindow = true
			break
		}
	}
	if !hasAvailCapInCompactedWindow {
		t.Fatalf("T14: expected <available_capabilities> (with 知识库 MCP) to remain present in post-compaction window")
	}

	// =========================================================================
	// Turn 15 & Turn 16: Post-compaction follow-up restores 100% byte-identical prefix
	// AND exercises PM-212 verify -> suspended anti-thrash fuse!
	// =========================================================================
	setTurn("T15")
	sendTurn("好的，请按新里程碑拆分任务", nil)
	t15Call := getCalls("T15")[0]

	v27AssertPrefixIdentical(t, t14Call, t15Call, len(t14Call.MessageHash), "T14->T15(post-compaction)")
	u15Text := t15Call.Req.Messages[len(t15Call.Req.Messages)-1].CombinedText()
	if strings.Contains(u15Text, "<hot_memories>") || strings.Contains(u15Text, "<available_capabilities>") {
		t.Fatalf("T15: <hot_memories> and <available_capabilities> must NOT repeat in follow-up U_15")
	}
	segAfterT15, _ := memStore.GetOpenTopicSegment(ctx, bot.UserID, bot.ID)
	if segAfterT15.CompactionState != store.CompactionStateSuspended {
		t.Fatalf("T15 (PM-212): expected CompactionState transition verify -> suspended when still >= trigger, got %q", segAfterT15.CompactionState)
	}

	// Turn 16 while suspended: even with LastPromptInputTokens=110,000 >= trigger, MUST NOT compact again!
	setTurn("T16")
	sendTurn("确认防抖熔断生效且前缀继续 100% 一致", nil)
	t16Call := getCalls("T16")[0]

	if compactionCalled.Load() != 1 {
		t.Fatalf("T16 (PM-212): suspended state must prevent compaction thrashing; compaction count=%d", compactionCalled.Load())
	}
	v27AssertPrefixIdentical(t, t15Call, t16Call, len(t15Call.MessageHash), "T15->T16(suspended-stable)")

	// Bonus: manual CloseTopicSegment starts a clean new segment where BOTH <hot_memories> and <available_capabilities>
	// are freshly re-injected on the first turn, and the very next turn immediately restores 100% byte-identical prefix!
	if _, err := env.app.Assembler.CloseTopicSegment(ctx, bot.UserID, bot.ID, fixedNow); err != nil {
		t.Fatalf("CloseTopicSegment: %v", err)
	}
	setTurn("T17")
	sendTurn("开启新话题，确认热记忆和能力概览重新注入", nil)
	t17Call := getCalls("T17")[0]
	u17Text := t17Call.Req.Messages[len(t17Call.Req.Messages)-1].CombinedText()
	if !strings.Contains(u17Text, "<hot_memories>") || !strings.Contains(u17Text, "<available_capabilities>") {
		t.Fatalf("T17: expected fresh <hot_memories> and <available_capabilities> re-injection in new segment, got: %s", u17Text)
	}
	setTurn("T18")
	sendTurn("新话题第二轮，确认恢复 100% 字节级前缀一致", nil)
	t18Call := getCalls("T18")[0]
	v27AssertPrefixIdentical(t, t17Call, t18Call, len(t17Call.MessageHash), "T17->T18(new-segment-stable)")
}

// =============================================================================
// Cross-Layer HTTP/httptest.Server Integration Tests (Admin + Real Providers)
// =============================================================================

func TestV27_E2E_AdminModel_APIFormatAndSupportsCaching_RoundTrip(t *testing.T) {
	env := newTestEnv(t)
	token := env.loginOwner(t).AccessToken

	// 1. Omitted supports_caching on known family ("gpt-5") -> defaults to true; omitted api_format -> "auto".
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-5",
		DisplayName:     "GPT-5 Auto",
		SupportsTools:   true,
		ContextWindow:   200000,
		MaxOutputTokens: 8192,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create gpt-5 status=%d body=%s", resp.StatusCode, string(raw))
	}
	gpt5 := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	if !gpt5.SupportsCaching {
		t.Fatalf("expected omitted supports_caching on gpt-5 to infer true")
	}
	if gpt5.APIFormat != string(protocol.ModelAPIFormatAuto) {
		t.Fatalf("expected omitted api_format to normalize to auto, got %q", gpt5.APIFormat)
	}

	// 2. Explicit supports_caching=false on known family ("claude-sonnet-4") -> strictly preserved as false!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "anthropic/claude-sonnet-4",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
		DisplayName:     "Claude NoCache",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(false),
		ContextWindow:   200000,
		MaxOutputTokens: 8192,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create claude-nocache status=%d body=%s", resp.StatusCode, string(raw))
	}
	claudeNoCache := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	if claudeNoCache.SupportsCaching {
		t.Fatalf("expected explicit supports_caching=false to be preserved")
	}
	if claudeNoCache.APIFormat != string(protocol.ModelAPIFormatOpenAIChat) {
		t.Fatalf("expected api_format=openai_chat, got %q", claudeNoCache.APIFormat)
	}

	// 3. Omitted supports_caching on unknown model -> defaults to false.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "custom-internal-7b",
		DisplayName:     "Custom 7B",
		SupportsTools:   true,
		ContextWindow:   32768,
		MaxOutputTokens: 4096,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create custom-7b status=%d body=%s", resp.StatusCode, string(raw))
	}
	custom7B := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	if custom7B.SupportsCaching {
		t.Fatalf("expected unknown model omitted supports_caching to infer false")
	}

	// 4. Invalid api_format -> 400 validation error.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-5",
		APIFormat:       "invalid_wire_proto",
		DisplayName:     "Bad Proto",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid api_format, got %d", resp.StatusCode)
	}

	// 5. PATCH UpdateModel updates api_format -> openai_responses and supports_caching -> true, visible in GET /v1/admin/models & GET /v1/models.
	newFmt := string(protocol.ModelAPIFormatOpenAIResponses)
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/models/"+gpt5.ID, token, protocol.UpdateModelRequest{
		APIFormat:       &newFmt,
		SupportsCaching: protocol.BoolPtr(true),
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch gpt-5 status=%d body=%s", resp.StatusCode, string(raw))
	}
	updated := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	if updated.APIFormat != string(protocol.ModelAPIFormatOpenAIResponses) || !updated.SupportsCaching {
		t.Fatalf("unexpected patched model: %+v", updated)
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/models", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list user models status=%d body=%s", resp.StatusCode, string(raw))
	}
	models := decodeEnvelope[struct {
		Models []protocol.ModelDTO `json:"models"`
	}](t, raw).Data.Models
	if len(models) == 0 || models[0].APIFormat != string(protocol.ModelAPIFormatOpenAIResponses) || !models[0].SupportsCaching {
		t.Fatalf("expected user GET /v1/models round-trip to reflect api_format=openai_responses & supports_caching=true, got %+v", models)
	}
}

func newV27RealProviderEnv(t *testing.T) (*testEnv, string, protocol.BotDTO) {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v27-real-wire-test-secret-32bytes!",
		PublicBaseURL:          "https://fairy.test.local",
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
	// Real llm.NewRouter with real Anthropic, OpenAI-Compat, OpenAI-Responses, and Gemini providers!
	router := llm.NewRouter(memStore, usageSvc, nil)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:         router,
		AttachmentStorage: attachment.NewMemoryAttachmentStorage(),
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
	token := env.loginOwner(t).AccessToken
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bot := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots[0]
	return env, token, bot
}

func TestV27_E2E_OpenAIResponses_WireFormat_ReasoningPassthrough_AndUsageLedger(t *testing.T) {
	var (
		mu       sync.Mutex
		reqCount int
		bodies   []map[string]any
		paths    []string
	)
	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(rawBody, &parsed)

		mu.Lock()
		reqCount++
		step := reqCount
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, parsed)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		writeSSE := func(evtType string, data string) {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evtType, data)
			if flusher != nil {
				flusher.Flush()
			}
		}

		if step == 1 {
			// Step 1: emit encrypted reasoning item + function_call (memory_search) + completed usage.
			writeSSE("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_enc_v27","encrypted_content":"enc_blob_secret_xyz"}}`)
			writeSSE("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_resp_1","name":"memory_search","arguments":""}}`)
			writeSSE("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"{\"query\":\"Goosefish\"}"}`)
			writeSSE("response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_1","arguments":"{\"query\":\"Goosefish\"}"}`)
			writeSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":10000,"input_tokens_details":{"cached_tokens":7500},"output_tokens":120}}}`)
			return
		}
		if step == 2 {
			// Step 2: deliver final reply via send_message function_call + completed usage.
			writeSSE("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_send_1","call_id":"call_send_1","name":"send_message","arguments":""}}`)
			writeSSE("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_send_1","delta":"{\"content\":\"Responses API 多步推理完成。\"}"}`)
			writeSSE("response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","output_index":0,"item_id":"fc_send_1","arguments":"{\"content\":\"Responses API 多步推理完成。\"}"}`)
			writeSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_2","status":"completed","usage":{"input_tokens":12000,"input_tokens_details":{"cached_tokens":9600},"output_tokens":200}}}`)
			return
		}
		// Step 3: post-send_message turn termination with 0 usage.
		writeSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_3","status":"completed","usage":{"input_tokens":0,"output_tokens":0}}}`)
	}))
	t.Cleanup(mockOpenAI.Close)

	env, token, bot := newV27RealProviderEnv(t)
	baseURL := mockOpenAI.URL
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:             protocol.ProviderOpenAICompat,
		ProviderModelID:      "gpt-5",
		APIFormat:            string(protocol.ModelAPIFormatOpenAIResponses),
		BaseURL:              &baseURL,
		APIKey:               "sk-test-responses",
		DisplayName:          "GPT-5 Responses",
		SupportsTools:        true,
		SupportsCaching:      protocol.BoolPtr(true),
		ContextWindow:        200000,
		MaxOutputTokens:      8192,
		PriceInputMicros:     1_250_000, // $1.25 / 1M
		PriceCacheReadMicros: 125_000,   // $0.125 / 1M
		PriceOutputMicros:    10_000_000,
		IsDefault:            true,
		IsEnabled:            true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "用 Responses API 检索记忆并回答",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send message status=%d body=%s", resp.StatusCode, string(raw))
	}
	sr := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, sr.RunID)

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 3 || paths[0] != "/responses" || paths[1] != "/responses" || paths[2] != "/responses" {
		t.Fatalf("expected 3 POST /responses calls (memory_search -> send_message -> end_turn), got paths=%v", paths)
	}
	// Verify Step 1 wire fields
	b1 := bodies[0]
	if b1["store"] != false {
		t.Fatalf("expected store=false, got %v", b1["store"])
	}
	if ck, _ := b1["prompt_cache_key"].(string); !strings.HasPrefix(ck, "fairy_") {
		t.Fatalf("expected fairy_ prompt_cache_key, got %q", ck)
	}
	if b1["prompt_cache_retention"] != "24h" {
		t.Fatalf("expected prompt_cache_retention=24h for gpt-5, got %v", b1["prompt_cache_retention"])
	}

	// Verify Step 2 stateless reasoning.encrypted_content passthrough from TurnExecutor!
	inputItems, _ := bodies[1]["input"].([]any)
	foundReasoningIdx, foundFuncCallIdx, foundFuncOutIdx := -1, -1, -1
	for i, rawItem := range inputItems {
		item, _ := rawItem.(map[string]any)
		switch item["type"] {
		case "reasoning":
			if item["id"] == "rs_enc_v27" && item["encrypted_content"] == "enc_blob_secret_xyz" {
				foundReasoningIdx = i
			}
		case "function_call":
			if item["call_id"] == "call_resp_1" {
				foundFuncCallIdx = i
			}
		case "function_call_output":
			if item["call_id"] == "call_resp_1" {
				foundFuncOutIdx = i
			}
		}
	}
	if foundReasoningIdx < 0 || foundFuncCallIdx < 0 || foundFuncOutIdx < 0 || !(foundReasoningIdx < foundFuncCallIdx && foundFuncCallIdx < foundFuncOutIdx) {
		t.Fatalf("expected reasoning -> function_call -> function_call_output order in Step 2 /responses input, got indices reasoning=%d fc=%d fco=%d",
			foundReasoningIdx, foundFuncCallIdx, foundFuncOutIdx)
	}

	// Verify normalized usage_ledger (zero double-billing) & prompt telemetry!
	entries, err := env.store.ListUsageEntries(context.Background(), store.UsageQueryFilter{UserID: &bot.UserID})
	if err != nil {
		t.Fatalf("ListUsageEntries: %v", err)
	}
	var chatEntries []store.UsageEntry
	for _, e := range entries {
		if e.CallType == protocol.CallTypeChatMain {
			chatEntries = append(chatEntries, e)
		}
	}
	if len(chatEntries) != 2 {
		t.Fatalf("expected 2 chat_main usage entries, got %d", len(chatEntries))
	}
	// Step 1: 10000 total, 7500 cached -> 2500 uncached
	if chatEntries[0].InputTokens != 2500 || chatEntries[0].CacheReadTokens != 7500 || chatEntries[0].OutputTokens != 120 {
		t.Fatalf("Step 1 normalized usage mismatch: %+v", chatEntries[0])
	}
	// Step 2: 12000 total, 9600 cached -> 2400 uncached
	if chatEntries[1].InputTokens != 2400 || chatEntries[1].CacheReadTokens != 9600 || chatEntries[1].OutputTokens != 200 {
		t.Fatalf("Step 2 normalized usage mismatch: %+v", chatEntries[1])
	}
	wantCost2 := protocol.CalculateCostUSDMicros(2400, 0, 9600, 200, 1_250_000, 0, 125_000, 10_000_000)
	if chatEntries[1].CostUSDMicros != wantCost2 {
		t.Fatalf("Step 2 CostUSDMicros=%d, want %d (zero double-billing)", chatEntries[1].CostUSDMicros, wantCost2)
	}
	seg, err := env.store.GetOpenTopicSegment(context.Background(), bot.UserID, bot.ID)
	if err != nil || seg == nil || seg.LastPromptInputTokens != 12000 {
		t.Fatalf("expected LastPromptInputTokens == 12000, got seg=%+v err=%v", seg, err)
	}
}

func TestV27_E2E_OpenAICompat_ClaudeCacheControl_AndNormalizedUsage(t *testing.T) {
	var (
		mu       sync.Mutex
		captured map[string]any
	)
	mockOpenRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		rawBody, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(rawBody, &parsed)
		mu.Lock()
		captured = parsed
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"cmpl_1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Claude OpenRouter OK\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"cmpl_1\",\"choices\":[],\"usage\":{\"prompt_tokens\":8000,\"completion_tokens\":100,\"prompt_tokens_details\":{\"cached_tokens\":6000,\"cache_write_tokens\":500}}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(mockOpenRouter.Close)

	env, token, bot := newV27RealProviderEnv(t)
	baseURL := mockOpenRouter.URL
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:              protocol.ProviderOpenAICompat,
		ProviderModelID:       "anthropic/claude-sonnet-4",
		APIFormat:             string(protocol.ModelAPIFormatOpenAIChat),
		BaseURL:               &baseURL,
		APIKey:                "sk-or-test",
		DisplayName:           "OpenRouter Claude Sonnet 4",
		SupportsTools:         true,
		SupportsCaching:       protocol.BoolPtr(true),
		ContextWindow:         200000,
		MaxOutputTokens:       8192,
		PriceInputMicros:      3_000_000,
		PriceCacheWriteMicros: 3_750_000,
		PriceCacheReadMicros:  300_000,
		PriceOutputMicros:     15_000_000,
		IsDefault:             true,
		IsEnabled:             true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "测试 OpenRouter Claude cache_control 断点注入",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", resp.StatusCode, string(raw))
	}
	sr := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, sr.RunID)

	mu.Lock()
	rawJSON, _ := json.Marshal(captured)
	mu.Unlock()
	if count := strings.Count(string(rawJSON), `"cache_control":{"type":"ephemeral"}`); count < 1 || count > 3 {
		t.Fatalf("expected 1..3 cache_control ephemeral breakpoints on OpenAI-Compat Claude payload, got %d", count)
	}

	entries, _ := env.store.ListUsageEntries(context.Background(), store.UsageQueryFilter{UserID: &bot.UserID})
	var chatEntry *store.UsageEntry
	for i := range entries {
		if entries[i].CallType == protocol.CallTypeChatMain {
			chatEntry = &entries[i]
			break
		}
	}
	if chatEntry == nil {
		t.Fatalf("expected chat_main usage entry")
	}
	// 8000 total - 6000 read - 500 write = 1500 uncached!
	if chatEntry.InputTokens != 1500 || chatEntry.CacheReadTokens != 6000 || chatEntry.CacheWriteTokens != 500 || chatEntry.OutputTokens != 100 {
		t.Fatalf("OpenRouter Claude normalized usage mismatch: %+v", *chatEntry)
	}
	wantCost := protocol.CalculateCostUSDMicros(1500, 500, 6000, 100, 3_000_000, 3_750_000, 300_000, 15_000_000)
	if chatEntry.CostUSDMicros != wantCost {
		t.Fatalf("CostUSDMicros=%d, want %d", chatEntry.CostUSDMicros, wantCost)
	}
}

func TestV27_E2E_DeepSeek_CacheHitMiss_ZeroDoubleBilling_AndPromptTelemetry(t *testing.T) {
	mockDeepSeek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"ds_1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"DeepSeek OK\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"ds_1\",\"choices\":[],\"usage\":{\"prompt_tokens\":10000,\"prompt_cache_hit_tokens\":8200,\"prompt_cache_miss_tokens\":1800,\"completion_tokens\":150}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(mockDeepSeek.Close)

	env, token, bot := newV27RealProviderEnv(t)
	baseURL := mockDeepSeek.URL
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:             protocol.ProviderOpenAICompat,
		ProviderModelID:      "deepseek-chat",
		APIFormat:            string(protocol.ModelAPIFormatOpenAIChat),
		BaseURL:              &baseURL,
		APIKey:               "sk-ds-test",
		DisplayName:          "DeepSeek Chat",
		SupportsTools:        true,
		SupportsCaching:      protocol.BoolPtr(true),
		ContextWindow:        128000,
		MaxOutputTokens:      8192,
		PriceInputMicros:     270_000, // $0.27 / 1M
		PriceCacheReadMicros: 70_000,  // $0.07 / 1M
		PriceOutputMicros:    1_100_000,
		IsDefault:            true,
		IsEnabled:            true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create deepseek model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "测试 DeepSeek 缓存命中率与防重复计费",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", resp.StatusCode, string(raw))
	}
	sr := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, sr.RunID)

	entries, _ := env.store.ListUsageEntries(context.Background(), store.UsageQueryFilter{UserID: &bot.UserID})
	var chatEntry *store.UsageEntry
	for i := range entries {
		if entries[i].CallType == protocol.CallTypeChatMain {
			chatEntry = &entries[i]
			break
		}
	}
	if chatEntry == nil {
		t.Fatalf("expected chat_main usage entry for DeepSeek")
	}
	if chatEntry.InputTokens != 1800 || chatEntry.CacheReadTokens != 8200 || chatEntry.CacheWriteTokens != 0 || chatEntry.OutputTokens != 150 {
		t.Fatalf("DeepSeek normalized usage mismatch: %+v", *chatEntry)
	}
	wantCost := protocol.CalculateCostUSDMicros(1800, 0, 8200, 150, 270_000, 0, 70_000, 1_100_000)
	if chatEntry.CostUSDMicros != wantCost {
		t.Fatalf("DeepSeek CostUSDMicros=%d, want %d (zero double-billing)", chatEntry.CostUSDMicros, wantCost)
	}
	hitRate := protocol.CalculateCacheHitRate(chatEntry.InputTokens, chatEntry.CacheWriteTokens, chatEntry.CacheReadTokens)
	if hitRate < 0.819 || hitRate > 0.821 {
		t.Fatalf("DeepSeek CacheHitRate=%.4f, want 0.8200", hitRate)
	}
	seg, err := env.store.GetOpenTopicSegment(context.Background(), bot.UserID, bot.ID)
	if err != nil || seg == nil || seg.LastPromptInputTokens != 10000 {
		t.Fatalf("expected DeepSeek LastPromptInputTokens == 10000, got seg=%+v err=%v", seg, err)
	}
}
