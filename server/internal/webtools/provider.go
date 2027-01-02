package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
)

// ToolProvider exposes cloud built-in web_search (always-loaded when configured, hidden otherwise)
// and web_fetch (deferred Exa /contents companion, also hidden when Exa is not configured).
type ToolProvider struct {
	svc *Service
}

func (s *Service) NewToolProvider() *ToolProvider {
	return &ToolProvider{svc: s}
}

func (p *ToolProvider) Name() string { return "internal_web" }

func (p *ToolProvider) Definitions(ctx context.Context, _ agent.ExecutionContext) []llm.ToolDefinition {
	if p.svc == nil || !p.svc.IsConfigured(ctx) {
		return nil
	}
	return []llm.ToolDefinition{webSearchDef(), webFetchDef()}
}

func (p *ToolProvider) Descriptors(ctx context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	if p.svc == nil || !p.svc.IsConfigured(ctx) {
		return nil
	}
	return []agent.ToolDescriptor{
		{
			ID:             "web_search",
			Source:         agent.ToolSourceBuiltinCloud,
			SourceKey:      "internal:web_search",
			Target:         agent.ExecutionTargetServer,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   true,
			CompanionTools: []string{"web_fetch"},
			// DisplayLabel and DomainGroup are LLM-facing (<available_capabilities> / tool_search),
			// kept pure English regardless of request locale; RunningLabel and ActionLabel are UI-facing (V3.2).
			DisplayLabel:   "web search",
			RunningLabel:   httpx.LocaleText(ctx, "正在联网搜索…", "Searching the web…"),
			ActionLabel:    httpx.LocaleText(ctx, "联网搜索", "Web search"),
			CapsuleMode:    agent.CapsuleModeHidden,
			DomainGroup:    "Web Search",
			SearchKeywords: []string{"搜索", "联网", "网页", "新闻", "最新", "search", "web", "google"},
			Definition:     webSearchDef(),
		},
		{
			ID:           "web_fetch",
			Source:       agent.ToolSourceBuiltinCloud,
			SourceKey:    "internal:web_fetch",
			Target:       agent.ExecutionTargetServer,
			RiskLevel:    agent.RiskL1Read,
			AlwaysLoaded: false,
			// DisplayLabel and DomainGroup are LLM-facing (<available_capabilities> / tool_search),
			// kept pure English regardless of request locale; RunningLabel and ActionLabel are UI-facing (V3.2).
			DisplayLabel:   "fetch webpage",
			RunningLabel:   httpx.LocaleText(ctx, "正在读取网页…", "Reading webpage…"),
			ActionLabel:    httpx.LocaleText(ctx, "读取了网页", "Read webpage"),
			CapsuleMode:    agent.CapsuleModeHidden,
			DomainGroup:    "Web Fetch",
			SearchKeywords: []string{"网页", "链接", "抓取", "打开", "阅读", "正文", "url", "http", "https", "webpage", "article", "fetch"},
			Definition:     webFetchDef(),
		},
	}
}

func (p *ToolProvider) InspectTool(ctx context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	switch call.Name {
	case "web_search":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        "internal:web_search",
			ServiceLabel:     httpx.LocaleText(ctx, "联网搜索", "Web search"),
			DisplayStatus:    httpx.LocaleText(ctx, "正在联网搜索…", "Searching the web…"),
			RequiresApproval: false,
		}
	case "web_fetch":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        "internal:web_fetch",
			ServiceLabel:     httpx.LocaleText(ctx, "网页读取", "Webpage reader"),
			DisplayStatus:    httpx.LocaleText(ctx, "正在读取网页…", "Reading webpage…"),
			RequiresApproval: false,
		}
	default:
		return agent.ToolCallInspection{}
	}
}

func (p *ToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if p.svc == nil {
		return agent.ToolExecutionResult{Content: "webtools service unavailable", IsError: true}, fmt.Errorf("webtools service unavailable")
	}
	switch call.Name {
	case "web_search":
		var args struct {
			Query          string   `json:"query"`
			Objective      string   `json:"objective"`
			Count          int      `json:"count"`
			Freshness      string   `json:"freshness"`
			AllowedDomains []string `json:"allowed_domains"`
			BlockedDomains []string `json:"blocked_domains"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		out, err := p.svc.SearchWithOptions(ctx, args.Query, SearchOptions{
			Objective:      args.Objective,
			Count:          args.Count,
			Freshness:      args.Freshness,
			AllowedDomains: args.AllowedDomains,
			BlockedDomains: args.BlockedDomains,
			UserID:         execCtx.UserID,
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: sanitizeWebToolErrorCtx(ctx, err), IsError: true}, err
		}
		query := strings.TrimSpace(args.Query)
		return agent.ToolExecutionResult{
			Content:      out.Formatted,
			Summary:      fmt.Sprintf(httpx.LocaleText(ctx, "已联网搜索「%s」，返回 %d 条结果", "Searched the web for \"%s\", returned %d results"), query, len(out.Results)),
			CapsuleMode:  agent.CapsuleModeHidden,
			RunningLabel: fmt.Sprintf(httpx.LocaleText(ctx, "正在搜索「%s」…", "Searching \"%s\"…"), query),
			ActionLabel:  fmt.Sprintf(httpx.LocaleText(ctx, "联网搜索「%s」", "Searched \"%s\""), query),
		}, nil

	case "web_fetch":
		var args struct {
			URL   string `json:"url"`
			Focus string `json:"focus"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		out, err := p.svc.Fetch(ctx, args.URL, args.Focus, execCtx.Model)
		browserUpgradeAvailable := canUpgradeWebFetchToBrowser(execCtx)
		if err != nil {
			errMsg := sanitizeWebToolErrorCtx(ctx, err)
			if browserUpgradeAvailable && isBrowserUpgradeError(err) {
				errMsg = errMsg + "\n" + browserUpgradeHintJSON
			}
			return agent.ToolExecutionResult{Content: errMsg, IsError: true}, err
		}
		content := out.Content
		if out.SPADetected && browserUpgradeAvailable {
			content = content + "\n" + browserUpgradeHintJSON
		}
		domain := extractDomain(out.FinalURL)
		label := domain
		if label == "" {
			label = args.URL
		}
		return agent.ToolExecutionResult{
			Content:         content,
			Summary:         fmt.Sprintf(httpx.LocaleText(ctx, "已读取网页 %s", "Read webpage %s"), label),
			OutputTruncated: out.Truncated,
			CapsuleMode:     agent.CapsuleModeHidden,
			RunningLabel:    fmt.Sprintf(httpx.LocaleText(ctx, "正在读取 %s…", "Reading %s…"), label),
			ActionLabel:     fmt.Sprintf(httpx.LocaleText(ctx, "读取了 %s", "Read %s"), label),
			TaintsWeb:       true,
			TaintedOrigin:   label,
		}, nil

	default:
		return agent.ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
}

func sanitizeWebToolError(err error) string {
	return sanitizeWebToolErrorCtx(context.Background(), err)
}

const browserUpgradeHintJSON = `{"hint":"SPA_OR_AUTH_REQUIRED_USE_BROWSER","suggestion":"Desktop browser automation is online. Call tool_search to load browser_navigate and browser_snapshot to inspect this page in the real browser."}`

func canUpgradeWebFetchToBrowser(execCtx agent.ExecutionContext) bool {
	return !execCtx.IsScheduled && !execCtx.Unattended &&
		execCtx.ClientOnline &&
		execCtx.ClientCapabilities != nil &&
		execCtx.ClientCapabilities.BrowserAutomation
}

func isBrowserUpgradeHTTPStatus(code int) bool {
	switch code {
	case 401, 403, 429, 503, 504:
		return true
	default:
		return false
	}
}

func isBrowserUpgradeError(err error) bool {
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(statusErr.ExaErrorTag)) {
	case "CRAWL_HTTP_401", "CRAWL_HTTP_403", "CRAWL_HTTP_429", "CRAWL_HTTP_503", "CRAWL_TIMEOUT", "CRAWL_LIVECRAWL_TIMEOUT":
		return true
	}
	return isBrowserUpgradeHTTPStatus(statusErr.StatusCode)
}

func sanitizeWebToolErrorCtx(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	loc := httpx.LocaleFromContext(ctx)
	blockedMsg := ssrfguard.UserMessageForLocale(ssrfguard.ErrSSRFBlocked, loc)
	if errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		msg := ssrfguard.UserMessageForLocale(err, loc)
		switch msg {
		case "", ssrfguard.MsgPrivateNotAllowed, ssrfguard.MsgPrivateNotAllowedEn:
			return blockedMsg
		default:
			return msg
		}
	}
	if errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		if msg := ssrfguard.UserMessageForLocale(err, loc); msg != "" {
			return msg
		}
		return blockedMsg
	}
	return err.Error()
}

func webSearchDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "web_search",
		Description: "Search the public web via Exa for up-to-date facts, documentation, news, or answers. Returns relevant results with titles, URLs, and focused highlights or compact text. Synthesize the findings naturally in your reply; do NOT output [1]/[2] inline citation markers or append a reference websites list unless the user explicitly asks for links or sources.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Natural-language search query describing the topic, expected source type, and time range instead of fragmented keyword strings.",
				},
				"objective": map[string]any{
					"type":        "string",
					"description": "Goal for this search turn; say which documents should rank first, which should be excluded, and what specific facts or figures to pull from them.",
				},
				"count": map[string]any{
					"type":        "integer",
					"description": "Number of results to return (optional; defaults to server setting, typically 1-10, max 20).",
					"minimum":     MinSearchNumResults,
					"maximum":     MaxSearchNumResults,
				},
				"allowed_domains": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional allowlist of domains, path prefixes, or wildcard subdomains (e.g. [\"go.dev\", \"docs.example.com/api\", \"*.golang.org\"]).",
				},
				"blocked_domains": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional blocklist of domains, path prefixes, or wildcard subdomains to exclude.",
				},
				"freshness": map[string]any{
					"type":        "string",
					"description": "Optional freshness override (\"default\", \"day\", \"hour\", \"live\"). Use \"live\"/\"hour\"/\"day\" only for breaking news, real-time prices, weather, or just-published updates; omit or use \"default\" for faster cached results.",
					"enum":        []string{"default", "day", "hour", "live"},
				},
			},
			"required": []string{"query"},
		},
	}
}

func webFetchDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "web_fetch",
		Description: "Fetch and extract clean readable Markdown content from a public HTTP/HTTPS webpage URL via Exa.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{
					"type":        "string",
					"description": "Public http:// or https:// URL to fetch.",
				},
				"focus": map[string]any{
					"type":        "string",
					"description": "Optional topic or question to focus extraction on for very long pages.",
				},
			},
			"required": []string{"url"},
		},
	}
}
