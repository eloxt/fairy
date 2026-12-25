package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	DefaultOverflowReadLimit = 12000
	MaxOverflowReadLimit     = 25000
	DefaultOverflowTTL       = store.ToolOverflowDefaultTTL
)

// OverflowManager persists full truncated tool outputs in PostgreSQL/MemoryStore
// and exposes the built-in read_tool_overflow tool for paginated UTF-8-safe retrieval.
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
			DisplayLabel: "分段读取长输出",
			RunningLabel: "正在读取完整工具输出…",
			ActionLabel:  "读取了分段输出",
			CapsuleMode:  CapsuleModeHidden,
			DomainGroup:  "核心工具",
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
		RefID  string `json:"ref_id"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, err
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
		Description: "Read a character-range slice of a previously truncated large tool output by its ref_id.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ref_id": map[string]any{
					"type":        "string",
					"description": "Overflow reference ID (e.g. ovf_a1b2c3d4e5f6) from a truncated tool output.",
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "Zero-based character offset to start reading from (default 0).",
					"default":     0,
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of characters to return (default 12000, max 25000).",
					"default":     DefaultOverflowReadLimit,
				},
			},
			"required": []string{"ref_id"},
		},
	}
}
