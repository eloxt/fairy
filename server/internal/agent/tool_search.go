package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	ToolSearchCacheTTL   = 30 * time.Minute // OPS-2: finite TTL
	ToolSearchLLMTimeout = 5 * time.Second  // Configurable default (PM-480)
	ToolSearchDefaultMax = 6
	ToolSearchMaxLimit   = 10
	toolSearchKeyPrefix  = "fairy:tool_search:"
)

// ToolSearchProvider implements the always-loaded tool_search meta-tool for lazy on-demand
// tool discovery with 30m StateCache caching, auxiliary non-thinking LLM ranking,
// deterministic bilingual lexical fallback, and companion-tool closure expansion.
type ToolSearchProvider struct {
	store      store.Store
	router     llm.Provider
	cache      realtime.StateCache
	usageSvc   *usage.Service
	llmTimeout time.Duration
}

func NewToolSearchProvider(st store.Store, router llm.Provider, cache realtime.StateCache, usageSvc *usage.Service) *ToolSearchProvider {
	timeout := ToolSearchLLMTimeout
	if raw := strings.TrimSpace(os.Getenv("FAIRY_TOOL_SEARCH_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 1000 && ms <= 30000 {
			timeout = time.Duration(ms) * time.Millisecond
		}
	}
	return &ToolSearchProvider{
		store:      st,
		router:     router,
		cache:      cache,
		usageSvc:   usageSvc,
		llmTimeout: timeout,
	}
}

// SetLLMTimeout overrides the auxiliary tool-router LLM timeout (clamped to 1s..30s).
func (p *ToolSearchProvider) SetLLMTimeout(d time.Duration) {
	if p == nil || d <= 0 {
		return
	}
	if d < time.Second {
		d = time.Second
	}
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	p.llmTimeout = d
}

func (p *ToolSearchProvider) effectiveLLMTimeout() time.Duration {
	if p != nil && p.llmTimeout > 0 {
		return p.llmTimeout
	}
	return ToolSearchLLMTimeout
}

func (p *ToolSearchProvider) Name() string { return "internal_tool_search" }

func (p *ToolSearchProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{toolSearchDef()}
}

func (p *ToolSearchProvider) Descriptors(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return []ToolDescriptor{
		{
			ID:           "tool_search",
			Source:       ToolSourceBuiltinCloud,
			SourceKey:    "internal:tool_search",
			Target:       ExecutionTargetServer,
			RiskLevel:    RiskL1Read,
			AlwaysLoaded: true,
			DisplayLabel: "tool search",
			RunningLabel: "正在查找可用工具…",
			ActionLabel:  "加载了扩展工具",
			CapsuleMode:  CapsuleModeHidden,
			DomainGroup:  "Core",
			Definition:   toolSearchDef(),
		},
	}
}

func (p *ToolSearchProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	if call.Name != "tool_search" {
		return ToolCallInspection{}
	}
	return ToolCallInspection{
		Found:            true,
		SourceKey:        "internal:tool_search",
		ServiceLabel:     "工具检索",
		DisplayStatus:    "正在查找可用工具…",
		RequiresApproval: false,
	}
}

func (p *ToolSearchProvider) Execute(ctx context.Context, execCtx ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if call.Name != "tool_search" {
		return ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return ToolExecutionResult{Content: "invalid arguments for tool_search (expected JSON with query, optional scope in all|cloud|connectors|client, optional limit): " + err.Error(), IsError: true}, err
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return ToolExecutionResult{Content: `{"loaded_tools":[],"message":"query is required"}`, IsError: true}, fmt.Errorf("query is required")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = ToolSearchDefaultMax
	}
	if limit > ToolSearchMaxLimit {
		limit = ToolSearchMaxLimit
	}
	scope := normalizeToolSearchScope(args.Scope)

	catalog := execCtx.ActiveCatalog
	if catalog == nil || len(catalog.DeferredIDs) == 0 {
		return ToolExecutionResult{
			Content:     `{"loaded_tools":[],"message":"No additional deferred tools are available to load."}`,
			CapsuleMode: CapsuleModeHidden,
		}, nil
	}

	candidateIDs := filterDeferredByScope(catalog, scope)
	if len(candidateIDs) == 0 {
		return ToolExecutionResult{
			Content:     fmt.Sprintf(`{"loaded_tools":[],"scope":%q,"message":"No additional deferred tools are available in the requested scope."}`, scope),
			CapsuleMode: CapsuleModeHidden,
		}, nil
	}

	// Build cache key scoped by catalog snapshot hash + browser mode + user/bot scope + search scope + normalized query + limit.
	normQuery := normalizeSearchQuery(query)
	scopeHash := shortHash(execCtx.UserID + "|" + execCtx.BotID)
	browserModeTag := catalog.BrowserMode
	if browserModeTag == "" {
		browserModeTag = "default"
	}
	cacheKey := fmt.Sprintf("%s%s:%s:%s:%s:%s:%d", toolSearchKeyPrefix, catalog.Hash(), browserModeTag, scopeHash, scope, shortHash(normQuery), limit)

	var matchedIDs []string
	cacheHit := false
	if p.cache != nil {
		if raw, ok, err := p.cache.GetKV(ctx, cacheKey); err == nil && ok && len(raw) > 0 {
			var cached []string
			if json.Unmarshal(raw, &cached) == nil {
				matchedIDs = filterExistingIDs(catalog, cached)
				cacheHit = true
			}
		}
	}

	if !cacheHit {
		// Per V2.4-A architecture: prefer auxiliary non-thinking LLM (configurable timeout, billed as call_type='tool_search')
		// and automatically fall back to deterministic bilingual lexical scoring when unavailable, failed, or empty.
		if p.router != nil {
			if llmIDs, err := p.llmSearch(ctx, execCtx, catalog, candidateIDs, query, limit); err == nil && len(llmIDs) > 0 {
				matchedIDs = llmIDs
			}
		}
		if len(matchedIDs) == 0 {
			lexIDs, _ := p.lexicalSearch(catalog, candidateIDs, query, limit)
			matchedIDs = lexIDs
		}

		// Expand companion tools via deterministic BFS closure (kept within scope when scope != all,
		// and always excluding disabled readonly_fallback browser tools).
		matchedIDs = catalog.ExpandCompanions(matchedIDs)
		allowedSet := make(map[string]bool, len(candidateIDs))
		for _, id := range candidateIDs {
			allowedSet[id] = true
		}
		if scope != "all" || catalog.BrowserMode == protocol.BrowserModeReadOnlyFallback {
			filtered := make([]string, 0, len(matchedIDs))
			for _, id := range matchedIDs {
				if IsBrowserToolDisabledInReadOnlyMode(id, catalog.BrowserMode) {
					continue
				}
				if scope != "all" && !allowedSet[id] {
					continue
				}
				filtered = append(filtered, id)
			}
			matchedIDs = filtered
		}
		if len(matchedIDs) > limit+4 {
			matchedIDs = matchedIDs[:limit+4]
		}

		if p.cache != nil {
			if encoded, err := json.Marshal(matchedIDs); err == nil {
				_ = p.cache.SetKV(ctx, cacheKey, encoded, ToolSearchCacheTTL)
			}
		}
	}

	// Filter out already-core tools for reporting, while keeping deferred activations.
	coreSet := make(map[string]bool, len(catalog.CoreIDs))
	for _, id := range catalog.CoreIDs {
		coreSet[id] = true
	}
	activated := make([]string, 0, len(matchedIDs))
	for _, id := range matchedIDs {
		if !coreSet[id] {
			activated = append(activated, id)
		}
	}

	items := make([]map[string]string, 0, len(activated))
	for _, id := range activated {
		d := catalog.ByID[id]
		items = append(items, map[string]string{
			"id":          d.ID,
			"domain":      d.DomainGroup,
			"description": d.Definition.Description,
		})
	}
	payload, _ := json.Marshal(map[string]any{
		"loaded_tools": activated,
		"tools":        items,
		"cache_hit":    cacheHit,
		"instruction":  "Full parameter schemas for the tools above are now loaded. You may invoke them directly in the next step.",
	})

	return ToolExecutionResult{
		Content:          string(payload),
		ActivatedToolIDs: activated,
		CapsuleMode:      CapsuleModeHidden,
		Summary:          fmt.Sprintf("已按需加载 %d 个工具", len(activated)),
	}, nil
}

func (p *ToolSearchProvider) resolveAuxModel(ctx context.Context, current store.Model) store.Model {
	if p.store != nil {
		for _, key := range []string{"extract_model_id", "context_compact_model_id"} {
			if rec, ok, err := p.store.GetSetting(ctx, key); err == nil && ok {
				var id string
				if json.Unmarshal(rec.ValueJSON, &id) == nil && strings.TrimSpace(id) != "" {
					if m, mErr := p.store.GetModelByID(ctx, strings.TrimSpace(id)); mErr == nil && m.Provider.IsChatProvider() {
						return m
					}
				}
			}
		}
	}
	return current
}

func (p *ToolSearchProvider) llmSearch(ctx context.Context, execCtx ExecutionContext, catalog *ToolCatalog, candidateIDs []string, query string, limit int) ([]string, error) {
	model := p.resolveAuxModel(ctx, execCtx.Model)
	if model.ProviderModelID == "" && model.Provider == "" {
		return nil, fmt.Errorf("no model available for tool_search")
	}

	allowedSet := make(map[string]bool, len(candidateIDs))
	var catalogLines strings.Builder
	for _, id := range candidateIDs {
		allowedSet[id] = true
		d := catalog.ByID[id]
		desc := strings.TrimSpace(d.Definition.Description)
		if len([]rune(desc)) > 120 {
			desc = string([]rune(desc)[:120]) + "…"
		}
		catalogLines.WriteString(fmt.Sprintf("- %s [%s]: %s\n", d.ID, d.DomainGroup, desc))
	}

	sysPrompt := `You are a fast tool router. Given the user's capability query and a list of available deferred tools, select up to the requested limit of most relevant tool IDs.
Return STRICT JSON ONLY: {"tool_ids": ["id1", "id2"]}. Never invent IDs not present in the list.`
	userPrompt := fmt.Sprintf("Query: %s\nMax tools: %d\n\nAvailable deferred tools:\n%s", query, limit, catalogLines.String())

	callCtx, cancel := context.WithTimeout(ctx, p.effectiveLLMTimeout())
	defer cancel()

	temp := 0.0
	stream, err := p.router.Stream(callCtx, llm.StreamRequest{
		Model:           model,
		SystemPrefix:    sysPrompt,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: userPrompt}},
		MaxTokens:       512,
		Temperature:     &temp,
		DisableThinking: true,
	})
	if err != nil {
		return nil, err
	}

	var (
		text      strings.Builder
		stepUsage llm.TokenUsage
	)
	for chunk := range stream {
		if chunk.Err != nil {
			return nil, chunk.Err
		}
		if chunk.Delta != "" {
			text.WriteString(chunk.Delta)
		}
		if chunk.Usage != nil {
			stepUsage = *chunk.Usage
		}
	}

	// Bill auxiliary call strictly under CallTypeToolSearch!
	if p.usageSvc != nil && execCtx.UserID != "" && !stepUsage.IsZero() {
		var botPtr *string
		if execCtx.BotID != "" {
			b := execCtx.BotID
			botPtr = &b
		}
		var modelIDPtr *string
		if model.ID != "" {
			mid := model.ID
			modelIDPtr = &mid
		}
		_, _ = p.usageSvc.RecordUsage(context.Background(), usage.RecordInput{
			UserID:           execCtx.UserID,
			BotID:            botPtr,
			CallType:         protocol.CallTypeToolSearch,
			ModelID:          modelIDPtr,
			Provider:         string(model.Provider),
			ModelName:        model.DisplayName,
			InputTokens:      stepUsage.InputTokens,
			CacheWriteTokens: stepUsage.CacheWriteTokens,
			CacheReadTokens:  stepUsage.CacheReadTokens,
			OutputTokens:     stepUsage.OutputTokens,
			PriceSnapshot: &usage.PriceSnapshot{
				InputMicros:      model.PriceInputMicros,
				CacheWriteMicros: model.PriceCacheWriteMicros,
				CacheReadMicros:  model.PriceCacheReadMicros,
				OutputMicros:     model.PriceOutputMicros,
			},
		})
	}

	raw := strings.TrimSpace(text.String())
	if start := strings.IndexByte(raw, '{'); start >= 0 {
		if end := strings.LastIndexByte(raw, '}'); end > start {
			raw = raw[start : end+1]
		}
	}
	var parsed struct {
		ToolIDs []string `json:"tool_ids"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, err
	}
	valid := filterExistingIDs(catalog, parsed.ToolIDs)
	scoped := make([]string, 0, len(valid))
	for _, id := range valid {
		if allowedSet[id] {
			scoped = append(scoped, id)
		}
	}
	if len(scoped) > limit {
		scoped = scoped[:limit]
	}
	return scoped, nil
}

// bilingualSynonyms expands common Chinese/English domain terms for resilient deterministic lexical search.
var bilingualSynonyms = map[string][]string{
	"邮件":       {"email", "mail", "inbox", "message", "send"},
	"邮箱":       {"email", "mail", "inbox"},
	"发邮件":      {"send", "email", "draft"},
	"日历":       {"calendar", "event", "meeting", "schedule"},
	"日程":       {"calendar", "event", "schedule", "reminder"},
	"会议":       {"calendar", "event", "meeting"},
	"提醒":       {"schedule", "reminder", "alarm", "timer"},
	"定时":       {"schedule", "reminder", "recurring"},
	"闹钟":       {"schedule", "reminder"},
	"网页":       {"web_fetch", "fetch", "url", "http", "webpage", "read"},
	"链接":       {"web_fetch", "fetch", "url", "link"},
	"抓取":       {"web_fetch", "fetch", "scrape"},
	"笔记":       {"note", "page", "doc"},
	"文档":       {"doc", "kb", "knowledge", "page"},
	"知识库":      {"kb", "knowledge", "search"},
	"代码":       {"repo", "code", "issue", "pr"},
	"仓库":       {"repo"},
	"mail":     {"email", "邮件"},
	"email":    {"mail", "邮件"},
	"calendar": {"event", "日历"},
	"reminder": {"schedule", "提醒"},
	"fetch":    {"web_fetch", "网页"},
	"webpage":  {"web_fetch", "网页"},
	"url":      {"web_fetch", "链接"},
	"文件":       {"file_read", "file_glob", "file_grep", "file_write", "file_edit", "file", "local"},
	"读取":       {"file_read", "read", "cat"},
	"写入":       {"file_write", "write", "save", "create"},
	"编辑":       {"file_edit", "edit", "modify", "patch"},
	"修改文件":     {"file_edit", "file_write", "edit", "write"},
	"目录":       {"file_glob", "glob", "dir", "folder"},
	"搜索文件":     {"file_grep", "file_glob", "grep", "glob", "find"},
	"查找文件":     {"file_glob", "file_grep", "glob", "find"},
	"命令":       {"shell_exec", "shell_output", "shell_kill", "shell", "command", "terminal"},
	"终端":       {"shell_exec", "shell", "terminal", "bash", "powershell"},
	"脚本":       {"shell_exec", "shell", "script", "exec"},
	"执行命令":     {"shell_exec", "shell", "exec", "run"},
	"file":     {"file_read", "file_glob", "file_grep", "file_write", "file_edit", "文件"},
	"glob":     {"file_glob", "目录", "查找文件"},
	"grep":     {"file_grep", "搜索文件"},
	"shell":    {"shell_exec", "shell_output", "shell_kill", "命令", "终端"},
	"bash":     {"shell_exec", "shell", "命令"},
	"powershell": {"shell_exec", "shell", "命令"},
	"terminal":   {"shell_exec", "shell", "终端"},
	"exec":       {"shell_exec", "命令"},
	// Phase 2 client & native UI synonyms (P2-1):
	"截屏":  {"screen_capture", "screenshot", "screen", "capture"},
	"截图":  {"screen_capture", "screenshot", "screen", "capture"},
	"看屏幕": {"screen_capture", "screenshot", "screen"},
	"剪贴板": {"clipboard_read", "clipboard_write", "clipboard", "paste", "copy"},
	"粘贴板": {"clipboard_read", "clipboard_write", "clipboard"},
	"图表":  {"ui_chart", "chart", "graph", "plot"},
	"柱状图": {"ui_chart", "bar", "chart"},
	"折线图": {"ui_chart", "line", "chart"},
	"饼图":  {"ui_chart", "pie", "donut", "chart"},
	"卡片":  {"ui_widget", "widget", "card"},
	"打开应用": {"open_resource", "app", "open"},
	"打开文件": {"open_resource", "file", "reveal", "open"},
	"提问":  {"ask_user_question", "question", "ask"},
	"单选":  {"ask_user_question", "question", "option"},
	"多选":  {"ask_user_question", "question", "multi_select"},
	"清单":  {"checklist", "ui_widget"},
	// V4.4 Browser Use synonyms:
	"浏览器":   {"browser_navigate", "browser_snapshot", "browser_click", "browser_type", "browser_screenshot", "browser"},
	"打开网页":  {"browser_navigate", "browser_snapshot", "browser"},
	"网页操作":  {"browser_navigate", "browser_click", "browser_type", "browser_snapshot", "browser"},
	"点击":    {"browser_click", "click", "browser"},
	"表单":    {"browser_type", "browser_select", "browser_click", "browser"},
	"填写":    {"browser_type", "browser_select", "browser"},
	"滚动":    {"browser_scroll", "scroll", "browser"},
	"标签页":   {"browser_tabs", "tabs", "browser"},
	"上传文件":  {"browser_upload_file", "upload", "browser"},
	"验证码":   {"browser_request_human", "captcha", "browser"},
	"人工接管":  {"browser_request_human", "handoff", "login", "browser"},
	"扫码登录":  {"browser_request_human", "login", "browser"},
	"browser": {"browser_navigate", "browser_snapshot", "browser_click", "browser_type", "browser_screenshot"},
	"navigate": {"browser_navigate", "browser_snapshot", "browser"},
	"snapshot": {"browser_snapshot", "browser"},
	"click":    {"browser_click", "browser"},
	// V4.5 Skills bilingual synonyms:
	"skill":    {"skill_read", "skill_save", "skill_delete", "skills"},
	"skills":   {"skill_read", "skill_save", "skill_delete", "skill"},
	"playbook": {"skill_read", "skill_save", "skill_delete", "skill"},
	"sop":      {"skill_read", "skill_save", "skill_delete", "skill"},
	"workflow": {"skill_read", "skill_save", "skill_delete", "skill"},
	"技能":       {"skill_read", "skill_save", "skill_delete", "skill", "skills"},
	"工作流":      {"skill_read", "skill_save", "skill_delete", "skill", "workflow"},
	"规范":       {"skill_read", "skill_save", "skill_delete", "skill", "sop"},
	"模板":       {"skill_read", "skill_save", "skill_delete", "skill", "template"},
	"upload":   {"browser_upload_file", "browser"},
	"captcha":  {"browser_request_human", "browser"},
	"handoff":  {"browser_request_human", "browser"},
}

func normalizeToolSearchScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cloud", "connectors", "client", "all":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "all"
	}
}

func filterDeferredByScope(catalog *ToolCatalog, scope string) []string {
	if catalog == nil {
		return nil
	}
	out := make([]string, 0, len(catalog.DeferredIDs))
	for _, id := range catalog.DeferredIDs {
		if IsBrowserToolDisabledInReadOnlyMode(id, catalog.BrowserMode) {
			continue
		}
		if scope == "" || scope == "all" {
			out = append(out, id)
			continue
		}
		d, ok := catalog.ByID[id]
		if !ok {
			continue
		}
		switch scope {
		case "cloud":
			if d.Source == ToolSourceBuiltinCloud {
				out = append(out, id)
			}
		case "connectors":
			if d.Source == ToolSourceConnectorOAuth || d.Source == ToolSourceRemoteMCP {
				out = append(out, id)
			}
		case "client":
			if d.Source == ToolSourceBuiltinClient || d.Target == ExecutionTargetClient {
				out = append(out, id)
			}
		}
	}
	return out
}

func (p *ToolSearchProvider) lexicalSearch(catalog *ToolCatalog, candidateIDs []string, query string, limit int) ([]string, float64) {
	tokens := expandQueryTokens(query)
	if len(tokens) == 0 {
		return nil, 0
	}

	type scored struct {
		id    string
		score float64
	}
	var results []scored
	for _, id := range candidateIDs {
		d := catalog.ByID[id]
		idLower := strings.ToLower(d.ID)
		rawMCPLower := strings.ToLower(d.RawMCPName)
		displayLower := strings.ToLower(d.DisplayLabel)
		domainLower := strings.ToLower(d.DomainGroup + " " + d.DisplayLabel)
		descLower := strings.ToLower(d.Definition.Description)
		kwLower := strings.ToLower(strings.Join(d.SearchKeywords, " "))
		idSegments := make(map[string]struct{}, 4)
		for _, seg := range strings.FieldsFunc(idLower, func(r rune) bool { return r == '_' || r == '-' }) {
			if seg != "" {
				idSegments[seg] = struct{}{}
			}
		}
		exactKeywords := make(map[string]struct{}, len(d.SearchKeywords))
		for _, kw := range d.SearchKeywords {
			if k := strings.ToLower(strings.TrimSpace(kw)); k != "" {
				exactKeywords[k] = struct{}{}
			}
		}

		// V2.7 Large MCP Server guard (>12 tools): require explicit per-tool match on exact ID,
		// raw MCP tool name (excluding shared server prefix), or display label rather than generic
		// server/domain keywords so a single broad query cannot bulk-load an entire large MCP server.
		largeMCP := d.Source == ToolSourceRemoteMCP && catalog.IsLargeMCPServer(d.SourceKey)
		toolNameOnly := rawMCPLower
		if toolNameOnly == "" && largeMCP {
			// Strip "mcp_<serverSlug>_" prefix derived from SourceKey (e.g. "mcp:bigsrv" -> "mcp_bigsrv_").
			serverPrefix := strings.ToLower(strings.ReplaceAll(d.SourceKey, ":", "_")) + "_"
			if strings.HasPrefix(idLower, serverPrefix) {
				toolNameOnly = strings.TrimPrefix(idLower, serverPrefix)
			}
		}
		explicitToolMatch := false

		score := 0.0
		for _, tok := range tokens {
			if tok == "" {
				continue
			}
			if idLower == tok || (toolNameOnly != "" && toolNameOnly == tok) {
				score += 10.0
				explicitToolMatch = true
			} else if largeMCP {
				if (toolNameOnly != "" && len(tok) >= 3 && strings.Contains(toolNameOnly, tok)) ||
					(displayLower != "" && len(tok) >= 3 && strings.Contains(displayLower, tok)) {
					score += 5.0
					explicitToolMatch = true
				}
				continue
			} else if strings.Contains(idLower, tok) || (rawMCPLower != "" && strings.Contains(rawMCPLower, tok)) {
				score += 5.0
				if _, exactSeg := idSegments[tok]; exactSeg {
					score += 2.0
				}
			}
			if strings.Contains(kwLower, tok) {
				score += 4.0
				if _, exactKW := exactKeywords[tok]; exactKW {
					score += 1.5
				}
			}
			if strings.Contains(domainLower, tok) {
				score += 3.5
			}
			if strings.Contains(descLower, tok) {
				score += 1.5
			}
		}
		if largeMCP && !explicitToolMatch {
			continue
		}
		if score > 0 {
			results = append(results, scored{id: id, score: score})
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].score != results[j].score {
			return results[i].score > results[j].score
		}
		return results[i].id < results[j].id
	})
	if len(results) == 0 {
		return nil, 0
	}
	if len(results) > limit {
		results = results[:limit]
	}
	out := make([]string, 0, len(results))
	for _, r := range results {
		out = append(out, r.id)
	}
	return out, results[0].score
}

func expandQueryTokens(query string) []string {
	lower := strings.ToLower(strings.TrimSpace(query))
	if lower == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var tokens []string
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		tokens = append(tokens, t)
	}

	// Split ASCII/space/punctuation words AND extract CJK bigrams/chunks.
	words := strings.FieldsFunc(lower, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
	})
	for _, w := range words {
		add(w)
		for _, sub := range strings.Split(w, "_") {
			if len(sub) >= 2 {
				add(sub)
			}
		}
	}

	// Match bilingual synonym keys anywhere inside the query (handles unspaced Chinese phrases like "帮我查一下邮件和日历").
	for key, syns := range bilingualSynonyms {
		if strings.Contains(lower, key) {
			add(key)
			for _, syn := range syns {
				add(syn)
			}
		}
	}
	return tokens
}

func normalizeSearchQuery(q string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(q)), " "))
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}

func filterExistingIDs(catalog *ToolCatalog, ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := catalog.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func toolSearchDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "tool_search",
		Description: "Search and load deferred tool schemas on demand (such as web_fetch, schedules, Gmail, Google Calendar, Notion, GitHub, or MCP tools). Call this whenever you need a capability listed in <available_capabilities> that is not yet loaded.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Natural language description or keywords of the capability/tool needed (e.g. 'fetch webpage', 'gmail send email', 'schedule reminder').",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of tools to load (default 6, max 10).",
					"default":     ToolSearchDefaultMax,
				},
				"scope": map[string]any{
					"type":        "string",
					"description": "Optional tool source scope filter: all (default), cloud, connectors, or client.",
					"enum":        []string{"all", "cloud", "connectors", "client"},
					"default":     "all",
				},
			},
			"required": []string{"query"},
		},
	}
}
