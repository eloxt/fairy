package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
)

// ToolProvider exposes cloud built-in web_search (always-loaded when configured, hidden otherwise)
// and web_fetch (deferred companion of web_search).
type ToolProvider struct {
	svc *Service
}

func (s *Service) NewToolProvider() *ToolProvider {
	return &ToolProvider{svc: s}
}

func (p *ToolProvider) Name() string { return "internal_web" }

func (p *ToolProvider) Definitions(ctx context.Context, _ agent.ExecutionContext) []llm.ToolDefinition {
	var out []llm.ToolDefinition
	if p.svc != nil && p.svc.IsConfigured(ctx) {
		out = append(out, webSearchDef())
	}
	out = append(out, webFetchDef())
	return out
}

func (p *ToolProvider) Descriptors(ctx context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	var out []agent.ToolDescriptor
	if p.svc != nil && p.svc.IsConfigured(ctx) {
		out = append(out, agent.ToolDescriptor{
			ID:             "web_search",
			Source:         agent.ToolSourceBuiltinCloud,
			SourceKey:      "internal:web_search",
			Target:         agent.ExecutionTargetServer,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   true,
			CompanionTools: []string{"web_fetch"},
			DisplayLabel:   "联网搜索",
			RunningLabel:   "正在联网搜索…",
			ActionLabel:    "联网搜索",
			CapsuleMode:    agent.CapsuleModeHidden,
			DomainGroup:    "联网搜索",
			SearchKeywords: []string{"搜索", "联网", "网页", "新闻", "最新", "search", "web", "google"},
			Definition:     webSearchDef(),
		})
	}
	out = append(out, agent.ToolDescriptor{
		ID:             "web_fetch",
		Source:         agent.ToolSourceBuiltinCloud,
		SourceKey:      "internal:web_fetch",
		Target:         agent.ExecutionTargetServer,
		RiskLevel:      agent.RiskL1Read,
		AlwaysLoaded:   false,
		DisplayLabel:   "抓取网页正文",
		RunningLabel:   "正在读取网页…",
		ActionLabel:    "读取了网页",
		CapsuleMode:    agent.CapsuleModeHidden,
		DomainGroup:    "联网浏览",
		SearchKeywords: []string{"网页", "链接", "抓取", "打开", "阅读", "正文", "url", "http", "https", "webpage", "article", "fetch"},
		Definition:     webFetchDef(),
	})
	return out
}

func (p *ToolProvider) InspectTool(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	switch call.Name {
	case "web_search":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        "internal:web_search",
			ServiceLabel:     "联网搜索",
			DisplayStatus:    "正在联网搜索…",
			RequiresApproval: false,
		}
	case "web_fetch":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        "internal:web_fetch",
			ServiceLabel:     "网页读取",
			DisplayStatus:    "正在读取网页…",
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
			Count          int      `json:"count"`
			Recency        string   `json:"recency"`
			AllowedDomains []string `json:"allowed_domains"`
			BlockedDomains []string `json:"blocked_domains"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
		}
		out, err := p.svc.SearchWithOptions(ctx, args.Query, SearchOptions{
			Count:          args.Count,
			Recency:        args.Recency,
			AllowedDomains: args.AllowedDomains,
			BlockedDomains: args.BlockedDomains,
		})
		if err != nil {
			return agent.ToolExecutionResult{Content: sanitizeWebToolError(err), IsError: true}, err
		}
		return agent.ToolExecutionResult{
			Content:      out.Formatted,
			Summary:      fmt.Sprintf("已联网搜索「%s」，返回 %d 条结果", strings.TrimSpace(args.Query), len(out.Results)),
			CapsuleMode:  agent.CapsuleModeHidden,
			RunningLabel: fmt.Sprintf("正在搜索「%s」…", strings.TrimSpace(args.Query)),
			ActionLabel:  fmt.Sprintf("联网搜索「%s」", strings.TrimSpace(args.Query)),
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
		if err != nil {
			return agent.ToolExecutionResult{Content: sanitizeWebToolError(err), IsError: true}, err
		}
		domain := extractDomain(out.FinalURL)
		label := domain
		if label == "" {
			label = args.URL
		}
		return agent.ToolExecutionResult{
			Content:         out.Content,
			Summary:         fmt.Sprintf("已读取网页 %s", label),
			OutputTruncated: out.Truncated,
			CapsuleMode:     agent.CapsuleModeHidden,
			RunningLabel:    fmt.Sprintf("正在读取 %s…", label),
			ActionLabel:     fmt.Sprintf("读取了 %s", label),
		}, nil

	default:
		return agent.ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
}

func sanitizeWebToolError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		msg := ssrfguard.UserMessage(err)
		switch msg {
		case "", ssrfguard.MsgPrivateNotAllowed:
			return ssrfguard.MsgBlockedSecurity
		default:
			return msg
		}
	}
	if errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		if msg := ssrfguard.UserMessage(err); msg != "" {
			return msg
		}
		return ssrfguard.MsgBlockedSecurity
	}
	return err.Error()
}

func webSearchDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "web_search",
		Description: "Search the public web for up-to-date facts, documentation, news, or answers. Returns relevant results with titles, URLs, and snippets. Synthesize the findings naturally in your reply; do NOT output [1]/[2] inline citation markers or append a reference websites list unless the user explicitly asks for links or sources.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Search query keywords.",
				},
				"count": map[string]any{
					"type":        "integer",
					"description": "Number of results to return (1-10, default 5).",
					"default":     DefaultSearchCount,
				},
				"recency": map[string]any{
					"type":        "string",
					"description": "Optional recency filter: day, week, month, or year.",
					"enum":        []string{"day", "week", "month", "year"},
				},
				"allowed_domains": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional allowlist of domains to restrict search results to (e.g. [\"go.dev\", \"github.com\"]).",
				},
				"blocked_domains": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional blocklist of domains to exclude from search results.",
				},
			},
			"required": []string{"query"},
		},
	}
}

func webFetchDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "web_fetch",
		Description: "Fetch and extract clean readable Markdown content from a public HTTP/HTTPS webpage URL.",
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
