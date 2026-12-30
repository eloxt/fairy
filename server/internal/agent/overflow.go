package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	DefaultOverflowReadLimit    = 12000
	MaxOverflowReadLimit        = 25000
	DefaultOverflowTTL          = store.ToolOverflowDefaultTTL
	DefaultOverflowContextLines = 2
	MaxOverflowContextLines     = 5
	DefaultOverflowMaxMatches   = 20
	MaxOverflowMaxMatches       = 50
	MaxOverflowQueryRunes       = 256
)

// OverflowSearchResult holds in-memory search matches from an overflow blob.
type OverflowSearchResult struct {
	Formatted    string
	MatchCount   int
	TotalLines   int
	TotalChars   int
	Truncated    bool
}

// OverflowManager persists full truncated tool outputs in PostgreSQL/MemoryStore
// and exposes the built-in read_tool_overflow tool for paginated UTF-8-safe retrieval and in-memory search.
type OverflowManager struct {
	store store.Store
	ttl   time.Duration
	nowFn func() time.Time
}

func NewOverflowManager(st store.Store) *OverflowManager {
	return &OverflowManager{
		store: st,
		ttl:   DefaultOverflowTTL,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

// StoreOverflow saves fullContent under a content-addressed ref_id (ovf_<sha256[:12]>)
// scoped to userID and returns the ref_id.
func (m *OverflowManager) StoreOverflow(ctx context.Context, userID, _ /* botID */, toolName, fullContent string) (string, error) {
	if m == nil || m.store == nil || userID == "" {
		return "", nil
	}
	refID := store.ComputeOverflowRefID(fullContent)
	now := m.nowFn()
	blob := store.ToolOverflowBlob{
		RefID:          refID,
		UserID:         userID,
		ToolName:       toolName,
		Content:        fullContent,
		CharCount:      utf8.RuneCountInString(fullContent),
		ByteSize:       len(fullContent),
		CreatedAt:      now,
		LastAccessedAt: now,
		ExpiresAt:      now.Add(m.ttl),
	}
	saved, err := m.store.UpsertToolOverflow(ctx, blob)
	if err != nil {
		return "", err
	}
	return saved.RefID, nil
}

// ReadSlice reads a rune-safe [offset, offset+limit) slice of an overflow blob owned by userID.
func (m *OverflowManager) ReadSlice(ctx context.Context, userID, refID string, offset, limit int) (string, int, bool, error) {
	if m == nil || m.store == nil {
		return "", 0, false, fmt.Errorf("overflow store unavailable")
	}
	refID = strings.TrimSpace(refID)
	if refID == "" {
		return "", 0, false, fmt.Errorf("ref_id is required")
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = DefaultOverflowReadLimit
	}
	if limit > MaxOverflowReadLimit {
		limit = MaxOverflowReadLimit
	}

	blob, err := m.store.GetToolOverflow(ctx, userID, refID, m.nowFn())
	if err != nil {
		return "", 0, false, err
	}
	runes := []rune(blob.Content)
	total := len(runes)
	if offset >= total {
		return "", total, false, nil
	}
	end := offset + limit
	hasMore := true
	if end >= total {
		end = total
		hasMore = false
	}
	return string(runes[offset:end]), total, hasMore, nil
}

// SearchBlob searches an overflow blob owned by userID in memory by substring or RE2 regex,
// returning compact line-numbered snippets with surrounding context lines.
func (m *OverflowManager) SearchBlob(
	ctx context.Context,
	userID, refID, query string,
	isRegex bool,
	contextLines, maxMatches int,
) (OverflowSearchResult, error) {
	if m == nil || m.store == nil {
		return OverflowSearchResult{}, fmt.Errorf("overflow store unavailable")
	}
	refID = strings.TrimSpace(refID)
	if refID == "" {
		return OverflowSearchResult{}, fmt.Errorf("ref_id is required")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return OverflowSearchResult{}, fmt.Errorf("query is required for search mode")
	}
	if utf8.RuneCountInString(query) > MaxOverflowQueryRunes {
		return OverflowSearchResult{}, fmt.Errorf("query exceeds max length of %d characters", MaxOverflowQueryRunes)
	}
	if contextLines < 0 {
		contextLines = 0
	}
	if contextLines > MaxOverflowContextLines {
		contextLines = MaxOverflowContextLines
	}
	if maxMatches <= 0 {
		maxMatches = DefaultOverflowMaxMatches
	}
	if maxMatches > MaxOverflowMaxMatches {
		maxMatches = MaxOverflowMaxMatches
	}

	var matcher func(string) bool
	if isRegex {
		re, err := regexp.Compile("(?i)" + query)
		if err != nil {
			return OverflowSearchResult{}, fmt.Errorf("invalid regex %q: %w", query, err)
		}
		matcher = re.MatchString
	} else {
		lowerQ := strings.ToLower(query)
		matcher = func(line string) bool {
			return strings.Contains(strings.ToLower(line), lowerQ)
		}
	}

	blob, err := m.store.GetToolOverflow(ctx, userID, refID, m.nowFn())
	if err != nil {
		return OverflowSearchResult{}, err
	}

	lines := strings.Split(strings.ReplaceAll(blob.Content, "\r\n", "\n"), "\n")
	totalLines := len(lines)
	totalChars := utf8.RuneCountInString(blob.Content)

	matchLineIdx := make([]int, 0, maxMatches)
	hitCap := false
	for i, line := range lines {
		if matcher(line) {
			if len(matchLineIdx) >= maxMatches {
				hitCap = true
				break
			}
			matchLineIdx = append(matchLineIdx, i)
		}
	}

	if len(matchLineIdx) == 0 {
		return OverflowSearchResult{
			Formatted:  fmt.Sprintf("[overflow_search ref_id=%s query=%q matches=0 total_lines=%d total_chars=%d]\n(No matching lines found; try different keywords or use offset/limit pagination)", refID, query, totalLines, totalChars),
			MatchCount: 0,
			TotalLines: totalLines,
			TotalChars: totalChars,
		}, nil
	}

	type lineRange struct{ start, end int }
	ranges := make([]lineRange, 0, len(matchLineIdx))
	matchedSet := make(map[int]bool, len(matchLineIdx))
	for _, idx := range matchLineIdx {
		matchedSet[idx] = true
		s := idx - contextLines
		if s < 0 {
			s = 0
		}
		e := idx + contextLines
		if e >= totalLines {
			e = totalLines - 1
		}
		if len(ranges) > 0 && s <= ranges[len(ranges)-1].end+1 {
			if e > ranges[len(ranges)-1].end {
				ranges[len(ranges)-1].end = e
			}
		} else {
			ranges = append(ranges, lineRange{start: s, end: e})
		}
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("[overflow_search ref_id=%s query=%q matches=%d truncated=%v total_lines=%d total_chars=%d]\n",
		refID, query, len(matchLineIdx), hitCap, totalLines, totalChars))

	const maxLineDisplayRunes = 800
	outputBudget := DefaultOverflowReadLimit
	outTruncated := hitCap

	for rIdx, rg := range ranges {
		if rIdx > 0 {
			sb.WriteString("---\n")
		}
		for i := rg.start; i <= rg.end; i++ {
			prefix := "  "
			if matchedSet[i] {
				prefix = "> "
			}
			lineText := lines[i]
			if utf8.RuneCountInString(lineText) > maxLineDisplayRunes {
				lineRunes := []rune(lineText)
				lineText = string(lineRunes[:maxLineDisplayRunes]) + "...[line truncated]"
			}
			formattedLine := fmt.Sprintf("%sL%d: %s\n", prefix, i+1, lineText)
			if utf8.RuneCountInString(sb.String())+utf8.RuneCountInString(formattedLine) > outputBudget {
				sb.WriteString("... [search results hit output limit; narrow query or reduce context_lines]\n")
				outTruncated = true
				goto done
			}
			sb.WriteString(formattedLine)
		}
	}

done:
	return OverflowSearchResult{
		Formatted:  strings.TrimRight(sb.String(), "\n"),
		MatchCount: len(matchLineIdx),
		TotalLines: totalLines,
		TotalChars: totalChars,
		Truncated:  outTruncated,
	}, nil
}

// OverflowToolProvider exposes the built-in always-loaded read_tool_overflow tool.
type OverflowToolProvider struct {
	mgr *OverflowManager
}

func NewOverflowToolProvider(mgr *OverflowManager) *OverflowToolProvider {
	return &OverflowToolProvider{mgr: mgr}
}

func (p *OverflowToolProvider) Name() string { return "internal_overflow" }

func (p *OverflowToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{readToolOverflowDef()}
}

func (p *OverflowToolProvider) Descriptors(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return []ToolDescriptor{
		{
			ID:           "read_tool_overflow",
			Source:       ToolSourceBuiltinCloud,
			SourceKey:    "internal:overflow",
			Target:       ExecutionTargetServer,
			RiskLevel:    RiskL1Read,
			AlwaysLoaded: true,
			DisplayLabel: "read overflow output",
			RunningLabel: "正在读取完整工具输出…",
			ActionLabel:  "读取了分段输出",
			CapsuleMode:  CapsuleModeHidden,
			DomainGroup:  "Core",
			Definition:   readToolOverflowDef(),
		},
	}
}

func (p *OverflowToolProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	if call.Name != "read_tool_overflow" {
		return ToolCallInspection{}
	}
	return ToolCallInspection{
		Found:            true,
		SourceKey:        "internal:overflow",
		ServiceLabel:     "长输出分段读取",
		DisplayStatus:    "正在读取完整工具输出…",
		RequiresApproval: false,
	}
}

func (p *OverflowToolProvider) Execute(ctx context.Context, execCtx ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if call.Name != "read_tool_overflow" {
		return ToolExecutionResult{Content: fmt.Sprintf("unsupported tool %q", call.Name), IsError: true}, fmt.Errorf("unsupported tool %q", call.Name)
	}
	var args struct {
		RefID        string `json:"ref_id"`
		Offset       int    `json:"offset"`
		Limit        int    `json:"limit"`
		Query        string `json:"query"`
		IsRegex      bool   `json:"is_regex"`
		ContextLines *int   `json:"context_lines"`
		MaxMatches   int    `json:"max_matches"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return ToolExecutionResult{Content: "invalid arguments for read_tool_overflow (expected JSON with ref_id, optional offset/limit or query): " + err.Error(), IsError: true}, err
	}

	if strings.TrimSpace(args.Query) != "" {
		ctxLines := DefaultOverflowContextLines
		if args.ContextLines != nil {
			ctxLines = *args.ContextLines
		}
		res, err := p.mgr.SearchBlob(ctx, execCtx.UserID, args.RefID, args.Query, args.IsRegex, ctxLines, args.MaxMatches)
		if err != nil {
			return ToolExecutionResult{
				Content: fmt.Sprintf("failed to search overflow %q: %v", args.RefID, err),
				IsError: true,
			}, err
		}
		return ToolExecutionResult{
			Content:      res.Formatted,
			Summary:      fmt.Sprintf("已在溢出输出中检索「%s」（命中 %d 处）", strings.TrimSpace(args.Query), res.MatchCount),
			CapsuleMode:  CapsuleModeHidden,
			RunningLabel: "正在检索完整工具输出…",
			ActionLabel:  "检索了分段输出",
		}, nil
	}

	offset := max(0, args.Offset)
	slice, total, hasMore, err := p.mgr.ReadSlice(ctx, execCtx.UserID, args.RefID, offset, args.Limit)
	if err != nil {
		return ToolExecutionResult{
			Content: fmt.Sprintf("failed to read overflow %q: %v", args.RefID, err),
			IsError: true,
		}, err
	}
	nextOffset := offset + utf8.RuneCountInString(slice)
	header := fmt.Sprintf("[overflow ref_id=%s offset=%d..%d total_chars=%d has_more=%v]\n", args.RefID, offset, nextOffset, total, hasMore)
	return ToolExecutionResult{
		Content:      header + slice,
		Summary:      fmt.Sprintf("已读取分段输出（%d-%d / 共 %d 字符）", offset, nextOffset, total),
		CapsuleMode:  CapsuleModeHidden,
		RunningLabel: "正在读取完整工具输出…",
		ActionLabel:  "读取了分段输出",
	}, nil
}

func readToolOverflowDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "read_tool_overflow",
		Description: "Read a character-range slice or search by keyword/regex inside a previously truncated or folded large tool output by its ref_id.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ref_id": map[string]any{
					"type":        "string",
					"description": "Overflow reference ID (e.g. ovf_a1b2c3d4e5f6) from a truncated or folded tool output.",
				},
				"query": map[string]any{
					"type":        "string",
					"description": "Optional keyword or regex to search lines inside the stored output instead of sequential pagination.",
				},
				"is_regex": map[string]any{
					"type":        "boolean",
					"description": "Whether query should be treated as a regular expression (default false).",
					"default":     false,
				},
				"context_lines": map[string]any{
					"type":        "integer",
					"description": "Number of surrounding context lines to include around each match (default 2, max 5).",
					"default":     DefaultOverflowContextLines,
				},
				"max_matches": map[string]any{
					"type":        "integer",
					"description": "Maximum number of matched lines to return in search mode (default 20, max 50).",
					"default":     DefaultOverflowMaxMatches,
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "Zero-based character offset to start reading from when query is not set (default 0).",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of characters to return when query is not set (default 12000, max 25000).",
					"default":     DefaultOverflowReadLimit,
				},
			},
			"required": []string{"ref_id"},
		},
	}
}
