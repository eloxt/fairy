package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultMaxSteps                    = 12
	DefaultToolCallTimeout             = 20 * time.Second
	AbsoluteMaxToolOutputRunes         = 32000 // Hard safety ceiling even when ToolExecutionResult.Skip3070Truncate is set
	NativePDFUnsupportedNoToolsMessage = "当前模型暂不支持直接阅读 PDF 文档，请切换支持文档或工具调用的模型"
)

var nativePDFFallbackToolIDs = []string{"attachment_read", "attachment_search"}

type nativePDFCompatMarker interface {
	MarkNativePDFUnsupported(ctx context.Context, modelKey string)
}

// ExecutionContext carries scoped identity, runtime metadata, and live progress emitter for tool providers.
type ExecutionContext struct {
	UserID              string
	BotID               string
	RunID               string
	SegmentID           string
	UserMessageID       string
	AssistantMessageID  string
	Timezone            string
	Model               store.Model
	IsScheduled         bool
	Unattended          bool
	SilentIfNoChange    bool
	AllowClientTools    bool
	ClientInstanceID    string
	ClientOnline        bool
	ClientPlatform      string
	ClientCapabilities  *protocol.ClientCapabilitiesDTO
	OnToolProgress      func(protocol.SSEToolProgressPayload)
	ApprovalTTL         time.Duration
	LoadedTools         []string
	FreezeToolExpansion bool
	LegacyEagerTools      bool              // Test-only backward compatibility mode for pre-V2.4 E2E tests
	AllowedTurnToolID     string            // PM-6: single-run L2_WRITE same_tool remember-for-turn allowance (never L3_EXEC)
	RememberedApprovalIDs map[string]string // PM-6: tool_name -> approved approval_id carried for client tiered execution
	ActiveCatalog         *ToolCatalog
	EmitProgress        func(AgentEvent)
	Metadata            map[string]any
}

type ToolExecutionResult struct {
	Content          string
	IsError          bool
	Summary          string
	MemoryEvents     []protocol.MemoryEventDTO
	Citations        []protocol.CitationDTO
	Images           []llm.ContentPart
	UIBlocks         []protocol.UIBlockDTO
	TodoItems        []protocol.TodoItemDTO
	HasTodoUpdate    bool
	PendingQuestions []protocol.ToolQuestionItemDTO
	ActivatedToolIDs []string
	CapsuleMode      string
	RunningLabel     string
	ActionLabel      string
	LinesAdded       int
	LinesRemoved     int
	DiffPreview      string
	OutputPreview    string
	OutputTruncated  bool
	Skip3070Truncate bool // Self-budgeted cloud read-only tools (e.g. attachment_read/search) skip 30/70 truncation up to AbsoluteMaxToolOutputRunes
	RevealPath       string
	ExitCode         *int
	DurationMs       int64
}

// ToolCallInspection describes metadata and write-approval requirements for a tool call.
type ToolCallInspection struct {
	Found            bool
	SourceKey        string
	ServiceLabel     string
	DisplayStatus    string
	RunningLabel     string
	ActionLabel      string
	CapsuleMode      string
	RequiresApproval bool
	RiskLevel        protocol.ToolApprovalRiskLevel
	ExecutionTarget  string
	ClientInstanceID string
	HumanTitle       string
	HumanFields      []protocol.ToolApprovalFieldDTO
	DiffPreview      string
	RevealPath       string
	UIMeta           map[string]any
	PrecheckError    string // Non-empty when a mandatory precheck (e.g. dry_run_diff) fails; returned directly to model without creating an approval card.
}

// ToolProvider plugs tools into TurnExecutor (cloud built-ins, memory, schedules, OAuth/MCP connectors, etc.).
type ToolProvider interface {
	Name() string
	Definitions(ctx context.Context, execCtx ExecutionContext) []llm.ToolDefinition
	Execute(ctx context.Context, execCtx ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error)
}

// ToolInspector is an optional interface implemented by ToolProviders that support
// human-friendly status labels and write-operation approval inspection.
type ToolInspector interface {
	InspectTool(ctx context.Context, execCtx ExecutionContext, call llm.ToolCall) ToolCallInspection
}

// PendingApproval captures the stateless pause/resume snapshot when TurnExecutor
// encounters a write tool requiring explicit user confirmation.
type PendingApproval struct {
	SourceKey          string                          `json:"source_key"`
	ServiceLabel       string                          `json:"service_label"`
	ToolCall           llm.ToolCall                    `json:"tool_call"`
	RemainingToolCalls []llm.ToolCall                  `json:"remaining_tool_calls,omitempty"`
	HumanTitle         string                          `json:"human_title"`
	HumanFields        []protocol.ToolApprovalFieldDTO `json:"human_fields"`
	RiskLevel          protocol.ToolApprovalRiskLevel  `json:"risk_level"`
	ExecutionTarget           string                          `json:"execution_target,omitempty"`
	ClientInstanceID          string                          `json:"client_instance_id,omitempty"`
	DiffPreview               string                          `json:"diff_preview,omitempty"`
	RevealPath                string                          `json:"reveal_path,omitempty"`
	UIMeta                    map[string]any                  `json:"ui_meta,omitempty"`
	SystemPrefix              string                          `json:"system_prefix"`
	SystemDynamic             string                          `json:"system_dynamic,omitempty"`
	Messages                  []llm.ChatMessage               `json:"messages"`
	PrefixContent             string                          `json:"prefix_content"`
	StepsUsed                 int                             `json:"steps_used"`
	MaxSteps                  int                             `json:"max_steps"`
	LoadedTools               []string                        `json:"loaded_tools,omitempty"`
	SegmentID                 string                          `json:"segment_id,omitempty"`
	ToolOutputsClearedThrough int64                           `json:"tool_outputs_cleared_through,omitempty"`
	ToolClearMarks            []store.ToolClearMark           `json:"tool_clear_marks,omitempty"`
	ToolSteps                 []store.MessageToolStep         `json:"tool_steps,omitempty"`
	MessageSeqs               []int64                         `json:"message_seqs,omitempty"`
	NextToolSeq               int64                           `json:"next_tool_seq,omitempty"`
	FreezeToolExpansion       bool                            `json:"freeze_tool_expansion,omitempty"`
	CompactionState           string                          `json:"compaction_state,omitempty"`
	Timezone                  string                          `json:"timezone,omitempty"`
}

// PendingQuestion captures the stateless pause/resume snapshot when TurnExecutor
// encounters ask_user_question requiring structured user clarification.
type PendingQuestion struct {
	ToolCall                  llm.ToolCall                   `json:"tool_call"`
	RemainingToolCalls        []llm.ToolCall                 `json:"remaining_tool_calls,omitempty"`
	Questions                 []protocol.ToolQuestionItemDTO `json:"questions"`
	SystemPrefix              string                         `json:"system_prefix"`
	SystemDynamic             string                         `json:"system_dynamic,omitempty"`
	Messages                  []llm.ChatMessage              `json:"messages"`
	PrefixContent             string                         `json:"prefix_content"`
	StepsUsed                 int                            `json:"steps_used"`
	MaxSteps                  int                            `json:"max_steps"`
	LoadedTools               []string                       `json:"loaded_tools,omitempty"`
	SegmentID                 string                         `json:"segment_id,omitempty"`
	ToolOutputsClearedThrough int64                          `json:"tool_outputs_cleared_through,omitempty"`
	ToolClearMarks            []store.ToolClearMark          `json:"tool_clear_marks,omitempty"`
	ToolSteps                 []store.MessageToolStep        `json:"tool_steps,omitempty"`
	MessageSeqs               []int64                        `json:"message_seqs,omitempty"`
	NextToolSeq               int64                          `json:"next_tool_seq,omitempty"`
	FreezeToolExpansion       bool                           `json:"freeze_tool_expansion,omitempty"`
	CompactionState           string                         `json:"compaction_state,omitempty"`
	Timezone                  string                         `json:"timezone,omitempty"`
}

type ToolRegistry struct {
	providers []ToolProvider
}

func NewToolRegistry(providers ...ToolProvider) *ToolRegistry {
	return &ToolRegistry{providers: providers}
}

func (r *ToolRegistry) Register(p ToolProvider) {
	if p != nil {
		r.providers = append(r.providers, p)
	}
}

// Definitions returns deterministically ordered tool definitions across all registered providers:
// fixed built-in providers first (each sorted by tool name ASC), followed by external connector tools
// (which preserve deterministic (source_key ASC, tool_name ASC) ordering from their provider).
func (r *ToolRegistry) Definitions(ctx context.Context, execCtx ExecutionContext) []llm.ToolDefinition {
	if r == nil {
		return nil
	}
	var out []llm.ToolDefinition
	for _, p := range r.providers {
		defs := append([]llm.ToolDefinition(nil), p.Definitions(ctx, execCtx)...)
		if p.Name() != "external_connectors" {
			sort.Slice(defs, func(i, j int) bool {
				return defs[i].Name < defs[j].Name
			})
		}
		out = append(out, defs...)
	}
	return out
}

func (r *ToolRegistry) Inspect(ctx context.Context, execCtx ExecutionContext, call llm.ToolCall) ToolCallInspection {
	if r == nil {
		return ToolCallInspection{}
	}
	if execCtx.ActiveCatalog != nil {
		if p, ok := execCtx.ActiveCatalog.ProviderByID[call.Name]; ok {
			mappedCall := call
			if orig, ok := execCtx.ActiveCatalog.OriginalIDMap[call.Name]; ok && orig != "" {
				mappedCall.Name = orig
			}
			if inspector, ok := p.(ToolInspector); ok {
				if insp := inspector.InspectTool(ctx, execCtx, mappedCall); insp.Found {
					return insp
				}
			}
		}
	}
	for _, p := range r.providers {
		if inspector, ok := p.(ToolInspector); ok {
			if insp := inspector.InspectTool(ctx, execCtx, call); insp.Found {
				return insp
			}
		}
	}
	return ToolCallInspection{}
}

func (r *ToolRegistry) Execute(ctx context.Context, execCtx ExecutionContext, call llm.ToolCall) (string, ToolExecutionResult, error) {
	if r == nil {
		return "", ToolExecutionResult{Content: "tool registry empty", IsError: true}, fmt.Errorf("unknown tool %q", call.Name)
	}
	if execCtx.ActiveCatalog != nil {
		if p, ok := execCtx.ActiveCatalog.ProviderByID[call.Name]; ok {
			mappedCall := call
			if orig, ok := execCtx.ActiveCatalog.OriginalIDMap[call.Name]; ok && orig != "" {
				mappedCall.Name = orig
			}
			res, err := p.Execute(ctx, execCtx, mappedCall)
			return p.Name(), res, err
		}
	}
	for _, p := range r.providers {
		for _, def := range p.Definitions(ctx, execCtx) {
			if def.Name == call.Name {
				res, err := p.Execute(ctx, execCtx, call)
				return p.Name(), res, err
			}
		}
	}
	return "", ToolExecutionResult{Content: fmt.Sprintf("unknown tool %q", call.Name), IsError: true}, fmt.Errorf("unknown tool %q", call.Name)
}

// AgentEvent represents a normalized streaming event emitted by TurnExecutor.
type AgentEvent struct {
	Type      protocol.SSEEventType
	Timestamp time.Time
	Data      any
}

type UsageHook func(ctx context.Context, execCtx ExecutionContext, usage llm.TokenUsage) (costUSDMicros int64, err error)

type TurnRequest struct {
	ExecCtx              ExecutionContext
	SystemPrefix         string
	SystemDynamic        string
	Messages             []llm.ChatMessage
	MaxSteps             int
	StartStep            int
	InitialContent       string
	PendingToolCalls     []llm.ToolCall
	ToolTimeout          time.Duration
	RecallMeta           *protocol.RecallMetaDTO
	InitialLoadedTools   []string
	InitialUIBlocks      []protocol.UIBlockDTO
	InitialTodoItems     []protocol.TodoItemDTO
	FreezeToolExpansion  bool
	OverflowManager      *OverflowManager
	MaxToolOutputRunes      int
	MaxActiveTools          int
	ContextHardBudgetTokens int
	InitialToolWatermark    int64
	InitialToolClearMarks   []store.ToolClearMark
	InitialToolSteps        []store.MessageToolStep
	MessageSeqs             []int64
	NextToolSeq             int64
	PrefixDiagCache         *PrefixDiagCache
	ReanchorReason          string
	CompactionState         string
	FoldToolOutputs         func(messages []llm.ChatMessage, hardBudgetTokens int, currentWatermark int64, messageSeqs []int64) (folded []llm.ChatMessage, foldedCount int, newWatermark int64)
	FoldToolOutputsV27      func(messages []llm.ChatMessage, hardBudgetTokens int, currentWatermark int64, messageSeqs []int64, clearMarks []store.ToolClearMark) (folded []llm.ChatMessage, foldedCount int, newWatermark int64, newMark *store.ToolClearMark)
	OnToolOutputsCleared    func(ctx context.Context, clearedThrough int64)
	OnToolClearMark         func(ctx context.Context, mark store.ToolClearMark)
	OnLoadedToolsChanged       func(ctx context.Context, loadedTools []string)
	OnUIBlocksChanged          func(ctx context.Context, blocks []protocol.UIBlockDTO)
	OnTodoItemsChanged         func(ctx context.Context, items []protocol.TodoItemDTO)
	OnActivateAttachmentTools  func(ctx context.Context) []llm.ToolDefinition
	OnMarkNativePDFUnsupported func(ctx context.Context, modelKey string)
	OnEvent                    func(AgentEvent)
}

type TurnResult struct {
	Content                   string
	Status                    protocol.MessageStatus
	EmptyCanceled             bool
	SuppressedNoOutput        bool
	NotificationSummary       string
	MemoryEvents              []protocol.MemoryEventDTO
	ToolTraces                []protocol.ToolTraceDTO
	ToolSteps                 []store.MessageToolStep
	Citations                 []protocol.CitationDTO
	UIBlocks                  []protocol.UIBlockDTO
	TodoItems                 []protocol.TodoItemDTO
	LoadedTools               []string
	ToolOutputsClearedThrough int64
	ToolClearMarks            []store.ToolClearMark
	LastPromptInputTokens     int64
	LastPromptEstTokens       int64
	MessageSeqs               []int64
	NextToolSeq               int64
	TotalUsage                llm.TokenUsage
	TotalCost                 int64
	Steps                     int
	PendingApproval           *PendingApproval
	PendingQuestion           *PendingQuestion
}

type TurnHandler func(ctx context.Context, req TurnRequest) (TurnResult, error)

// Middleware wraps TurnExecutor execution for cross-cutting concerns (metrics, V2 approval gates, etc.).
type Middleware func(next TurnHandler) TurnHandler

// TurnExecutor is a stateless event-driven agent loop implementing Fairy V2.4-A Tool Engine v2.
type TurnExecutor struct {
	provider        llm.Provider
	registry        *ToolRegistry
	usageHook       UsageHook
	maxSteps        int
	toolTimeout     time.Duration
	overflowManager *OverflowManager
	middlewares     []Middleware
}

func NewTurnExecutor(provider llm.Provider, registry *ToolRegistry, usageHook UsageHook, middlewares ...Middleware) *TurnExecutor {
	return &TurnExecutor{
		provider:    provider,
		registry:    registry,
		usageHook:   usageHook,
		maxSteps:    DefaultMaxSteps,
		toolTimeout: DefaultToolCallTimeout,
		middlewares: middlewares,
	}
}

func (e *TurnExecutor) SetMaxSteps(maxSteps int) {
	if maxSteps > 0 {
		e.maxSteps = maxSteps
	}
}

func (e *TurnExecutor) SetToolTimeout(timeout time.Duration) {
	if timeout > 0 {
		e.toolTimeout = timeout
	}
}

func (e *TurnExecutor) SetOverflowManager(mgr *OverflowManager) {
	e.overflowManager = mgr
}

func (e *TurnExecutor) Execute(ctx context.Context, req TurnRequest) (TurnResult, error) {
	handler := e.runLoop
	for i := len(e.middlewares) - 1; i >= 0; i-- {
		handler = e.middlewares[i](handler)
	}
	return handler(ctx, req)
}

func (e *TurnExecutor) runLoop(ctx context.Context, req TurnRequest) (TurnResult, error) {
	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = e.maxSteps
	}
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	startStep := req.StartStep
	if startStep <= 0 {
		startStep = 1
	}
	toolTimeout := req.ToolTimeout
	if toolTimeout <= 0 {
		toolTimeout = e.toolTimeout
	}
	if toolTimeout <= 0 {
		toolTimeout = DefaultToolCallTimeout
	}
	maxOutputRunes := req.MaxToolOutputRunes
	if maxOutputRunes <= 0 {
		maxOutputRunes = DefaultMaxToolOutputRunes
	}
	maxActiveTools := req.MaxActiveTools
	if maxActiveTools <= 0 {
		maxActiveTools = DefaultMaxActiveTools
	}
	overflowMgr := req.OverflowManager
	if overflowMgr == nil {
		overflowMgr = e.overflowManager
	}

	emit := func(eventType protocol.SSEEventType, data any) {
		if req.OnEvent != nil {
			req.OnEvent(AgentEvent{
				Type:      eventType,
				Timestamp: time.Now().UTC(),
				Data:      data,
			})
		}
	}
	emitStatus := func(text string) {
		emit(protocol.SSEEventStatus, protocol.SSEStatusPayload{
			BotID:     req.ExecCtx.BotID,
			MessageID: req.ExecCtx.AssistantMessageID,
			Text:      text,
		})
	}

	execCtx := req.ExecCtx
	if req.FreezeToolExpansion {
		execCtx.FreezeToolExpansion = true
	}
	execCtx.EmitProgress = func(evt AgentEvent) {
		if evt.Timestamp.IsZero() {
			evt.Timestamp = time.Now().UTC()
		}
		if req.OnEvent != nil {
			req.OnEvent(evt)
		}
	}
	if execCtx.OnToolProgress == nil && req.OnEvent != nil {
		execCtx.OnToolProgress = func(p protocol.SSEToolProgressPayload) {
			emit(protocol.SSEEventToolProgress, p)
		}
	}

	if req.RecallMeta != nil {
		emit(protocol.SSEEventRecallMeta, req.RecallMeta)
	}

	// Build unified catalog and determine whether lazy tool loading is active.
	var (
		catalog         *ToolCatalog
		lazyMode        bool
		loadedTools     []string
		loadedSet       = make(map[string]bool)
		activeToolSet   = make(map[string]bool)
		usedInTurn      = make(map[string]bool)
		selfHealedTools = make(map[string]bool)
		tools           []llm.ToolDefinition
	)

	appendLoadedUnique := func(ids []string) bool {
		changed := false
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" || loadedSet[id] {
				continue
			}
			if catalog != nil {
				if _, exists := catalog.ByID[id]; !exists {
					continue
				}
			}
			loadedSet[id] = true
			loadedTools = append(loadedTools, id)
			changed = true
		}
		if changed {
			execCtx.LoadedTools = append([]string(nil), loadedTools...)
			if req.OnLoadedToolsChanged != nil {
				req.OnLoadedToolsChanged(ctx, append([]string(nil), loadedTools...))
			}
		}
		return changed
	}

	// Seed monotonic loaded_tools from request / execCtx.
	seedLoaded := req.InitialLoadedTools
	if len(seedLoaded) == 0 {
		seedLoaded = execCtx.LoadedTools
	}

	refreshActiveTools := func() {
		activeToolSet = make(map[string]bool)
		if !execCtx.Model.SupportsTools || e.registry == nil {
			tools = nil
			return
		}
		if !lazyMode {
			tools = e.registry.Definitions(ctx, execCtx)
			for _, td := range tools {
				activeToolSet[td.Name] = true
			}
			return
		}
		var requiredIDs []string
		for _, id := range BuiltinAttachmentToolIDs() {
			if loadedSet[id] || usedInTurn[id] {
				requiredIDs = append(requiredIDs, id)
			}
		}
		defs, activeIDs, _, _ := catalog.EnforceActiveToolsWithPriority(loadedTools, requiredIDs, usedInTurn, maxActiveTools)
		tools = defs
		for _, id := range activeIDs {
			activeToolSet[id] = true
		}
	}

	if execCtx.Model.SupportsTools && e.registry != nil {
		catalog = e.registry.BuildCatalog(ctx, execCtx)
		execCtx.ActiveCatalog = catalog
		_, hasToolSearch := catalog.ByID["tool_search"]
		lazyMode = hasToolSearch && !execCtx.LegacyEagerTools
		for _, id := range seedLoaded {
			if _, ok := catalog.ByID[id]; ok && !loadedSet[id] {
				loadedSet[id] = true
				loadedTools = append(loadedTools, id)
			}
		}
		execCtx.LoadedTools = append([]string(nil), loadedTools...)
		refreshActiveTools()
	}

	messages := append([]llm.ChatMessage(nil), req.Messages...)
	currentWatermark := req.InitialToolWatermark
	var (
		nextToolSeq int64
		messageSeqs []int64
	)
	if len(req.MessageSeqs) == len(messages) {
		messageSeqs = append([]int64(nil), req.MessageSeqs...)
		nextToolSeq = req.NextToolSeq
		for _, s := range messageSeqs {
			if s > nextToolSeq {
				nextToolSeq = s
			}
		}
		if nextToolSeq < currentWatermark {
			nextToolSeq = currentWatermark
		}
	} else {
		// Legacy caller without explicit MessageSeqs: number existing RoleTool messages
		// starting from 1 for pre-V2.7 watermark replay, then continue above currentWatermark.
		messageSeqs = make([]int64, len(messages))
		for i, m := range messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil {
				nextToolSeq++
				messageSeqs[i] = nextToolSeq
			}
		}
		if nextToolSeq < currentWatermark {
			nextToolSeq = currentWatermark
		}
	}
	appendMessage := func(msg llm.ChatMessage) {
		var seq int64
		if msg.Role == llm.RoleTool && msg.ToolResult != nil {
			nextToolSeq++
			seq = nextToolSeq
		}
		messages = append(messages, msg)
		messageSeqs = append(messageSeqs, seq)
	}
	var (
		fullText                 strings.Builder
		deltaSeq                 int64
		memoryEvents             []protocol.MemoryEventDTO
		toolTraces               []protocol.ToolTraceDTO
		toolSteps                = append([]store.MessageToolStep(nil), req.InitialToolSteps...)
		toolClearMarks           = append([]store.ToolClearMark(nil), req.InitialToolClearMarks...)
		citations                []protocol.CitationDTO
		uiBlocks                 = append([]protocol.UIBlockDTO(nil), req.InitialUIBlocks...)
		todoItems                = append([]protocol.TodoItemDTO(nil), req.InitialTodoItems...)
		citationURLSeen          = make(map[string]bool)
		totalUsage               llm.TokenUsage
		totalCost                int64
		lastPromptInputTokens    int64
		lastPromptEstTokens      int64
		stepCounter              int
		loopBreaker              = NewLoopBreaker(DefaultLoopBreakThreshold)
		forceFinalStep           bool
		forceFinalNoticeAppended bool
		runawayRetries           int
		cutoffRetries            int
		tokenLimitRetried        bool
		nativePDFFallbackUsed    bool
		pendingPDFCompatModelKey string
		hasVisibleBody           = strings.TrimSpace(req.InitialContent) != ""
		notificationSummary      string
		stepSuppressed           bool
		pendingReanchorReason    = strings.TrimSpace(req.ReanchorReason)
	)

	markNativePDFUnsupported := func(modelKey string) {
		key := strings.TrimSpace(modelKey)
		if key == "" {
			return
		}
		if req.OnMarkNativePDFUnsupported != nil {
			req.OnMarkNativePDFUnsupported(ctx, key)
			return
		}
		if marker, ok := e.provider.(nativePDFCompatMarker); ok {
			marker.MarkNativePDFUnsupported(ctx, key)
		}
	}

	activateAttachmentToolsForFallback := func() {
		// Bypass FreezeToolExpansion as an explicit Track A -> Track B fallback exception.
		for _, id := range nativePDFFallbackToolIDs {
			usedInTurn[id] = true
		}
		if catalog != nil {
			if appendLoadedUnique(nativePDFFallbackToolIDs) {
				refreshActiveTools()
			} else if lazyMode {
				refreshActiveTools()
			}
		}
		if req.OnActivateAttachmentTools != nil {
			extraDefs := req.OnActivateAttachmentTools(ctx)
			if len(extraDefs) > 0 {
				existing := make(map[string]bool, len(tools))
				for _, td := range tools {
					existing[td.Name] = true
				}
				var addedIDs []string
				for _, td := range extraDefs {
					name := strings.TrimSpace(td.Name)
					if name == "" {
						continue
					}
					usedInTurn[name] = true
					if !existing[name] {
						tools = append(tools, td)
						existing[name] = true
						activeToolSet[name] = true
					}
					if !loadedSet[name] {
						loadedSet[name] = true
						loadedTools = append(loadedTools, name)
						addedIDs = append(addedIDs, name)
					}
				}
				if len(addedIDs) > 0 {
					execCtx.LoadedTools = append([]string(nil), loadedTools...)
					if req.OnLoadedToolsChanged != nil {
						req.OnLoadedToolsChanged(ctx, append([]string(nil), loadedTools...))
					}
				}
			}
		}
	}

	tryNativePDFFallback := func(err error, curStepsRun int, stepEmittedVisible bool, stepToolCallCount int) (handled bool, retry bool, earlyRes *TurnResult) {
		if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return false, false, nil
		}
		var pdfErr *llm.NativePDFUnsupportedError
		if !errors.As(err, &pdfErr) {
			return false, false, nil
		}
		if nativePDFFallbackUsed || deltaSeq > 0 || hasVisibleBody || stepEmittedVisible || stepToolCallCount > 0 {
			return false, false, nil
		}
		if !execCtx.Model.SupportsTools {
			// Branch 1: model supports neither native PDF nor tools -> return clear Chinese notice,
			// NEVER attempt tool fallback and NEVER poison CompatStore.
			nativePDFFallbackUsed = true
			fullText.WriteString(NativePDFUnsupportedNoToolsMessage)
			deltaSeq++
			emit(protocol.SSEEventDelta, protocol.SSEDeltaPayload{
				Text: NativePDFUnsupportedNoToolsMessage,
				Seq:  deltaSeq,
			})
			res := TurnResult{
				Content:                   fullText.String(),
				Status:                    protocol.MessageStatusCompleted,
				NotificationSummary:       notificationSummary,
				MemoryEvents:              memoryEvents,
				ToolTraces:                toolTraces,
				ToolSteps:                 toolSteps,
				Citations:                 citations,
				UIBlocks:                  uiBlocks,
				TodoItems:                 todoItems,
				LoadedTools:               loadedTools,
				ToolOutputsClearedThrough: currentWatermark,
				ToolClearMarks:            toolClearMarks,
				LastPromptInputTokens:     lastPromptInputTokens,
				LastPromptEstTokens:       lastPromptEstTokens,
				MessageSeqs:               append([]int64(nil), messageSeqs...),
				NextToolSeq:               nextToolSeq,
				TotalUsage:                totalUsage,
				TotalCost:                 totalCost,
				Steps:                     curStepsRun,
			}
			return true, false, &res
		}
		// Branch 2: model supports tools -> replace ContentPartDocument with <attached_file ... />,
		// monotonically activate attachment_read + attachment_search (bypassing FreezeToolExpansion),
		// and run a single Track B retry. Persist CompatStore ONLY after the retry succeeds (PM D1).
		updatedMsgs, replaced := replaceDocumentPartsWithHandles(messages)
		if replaced == 0 {
			return false, false, nil
		}
		nativePDFFallbackUsed = true
		messages = updatedMsgs
		activateAttachmentToolsForFallback()
		pendingReanchorReason = "native_pdf_fallback"
		modelKey := strings.TrimSpace(pdfErr.ModelKey)
		if modelKey == "" {
			modelKey = llm.CompatModelKey(execCtx.Model)
		}
		pendingPDFCompatModelKey = modelKey
		return true, true, nil
	}
	cacheKey := computePromptCacheKey(execCtx.UserID, execCtx.BotID)
	if req.InitialContent != "" {
		fullText.WriteString(req.InitialContent)
	}

	recordStepUsage := func(stepUsage llm.TokenUsage) {
		if stepUsage.IsZero() {
			return
		}
		totalUsage.InputTokens += stepUsage.InputTokens
		totalUsage.CacheWriteTokens += stepUsage.CacheWriteTokens
		totalUsage.CacheReadTokens += stepUsage.CacheReadTokens
		totalUsage.OutputTokens += stepUsage.OutputTokens

		var cost int64
		if e.usageHook != nil {
			c, err := e.usageHook(context.Background(), execCtx, stepUsage)
			if err == nil {
				cost = c
				totalCost += c
			}
		}
		modelID := execCtx.Model.ID
		callType := protocol.CallTypeChatMain
		if execCtx.IsScheduled {
			callType = protocol.CallTypeScheduledRun
		}
		emit(protocol.SSEEventUsage, protocol.SSEUsagePayload{
			ModelID:          &modelID,
			Provider:         string(execCtx.Model.Provider),
			ModelName:        execCtx.Model.DisplayName,
			CallType:         callType,
			InputTokens:      stepUsage.InputTokens,
			CacheWriteTokens: stepUsage.CacheWriteTokens,
			CacheReadTokens:  stepUsage.CacheReadTokens,
			OutputTokens:     stepUsage.OutputTokens,
			CostUSDMicros:    cost,
		})
	}

	mergeCitations := func(incoming []protocol.CitationDTO) []protocol.CitationDTO {
		if len(incoming) == 0 {
			return nil
		}
		added := make([]protocol.CitationDTO, 0, len(incoming))
		for _, c := range incoming {
			key := strings.TrimSpace(c.URL)
			if key == "" || citationURLSeen[key] {
				continue
			}
			citationURLSeen[key] = true
			c.Index = len(citations) + 1
			citations = append(citations, c)
			added = append(added, c)
		}
		return added
	}

	// executeToolBatch runs a sequence of tool calls; if any call requires approval or user question,
	// it stops immediately and returns a non-nil PendingApproval or PendingQuestion snapshot.
	executeToolBatch := func(stepNum int, assistantText string, calls []llm.ToolCall, stepEmittedLLMStatus bool, appendToLastStep bool) (*PendingApproval, *PendingQuestion, bool) {
		var stepRec *store.MessageToolStep
		if appendToLastStep && len(toolSteps) > 0 {
			stepRec = &toolSteps[len(toolSteps)-1]
		} else {
			pCalls := make([]store.PersistedToolCall, 0, len(calls))
			for _, c := range calls {
				pCalls = append(pCalls, store.PersistedToolCall{
					ID:        c.ID,
					Name:      c.Name,
					Arguments: append(json.RawMessage(nil), c.Arguments...),
				})
			}
			toolSteps = append(toolSteps, store.MessageToolStep{
				UserID:             execCtx.UserID,
				BotID:              execCtx.BotID,
				AssistantMessageID: execCtx.AssistantMessageID,
				StepIndex:          len(toolSteps) + 1,
				AssistantText:      assistantText,
				ToolCalls:          pCalls,
			})
			stepRec = &toolSteps[len(toolSteps)-1]
		}
		recordPersistedResult := func(callID, toolName, content string, isError bool, imgCount int, toolSeq int64) {
			persistedContent := content
			if imgCount > 0 {
				imgNote := fmt.Sprintf("[工具返回图片共 %d 张，已省略原始图像数据以节省存储]", imgCount)
				if strings.TrimSpace(persistedContent) == "" {
					persistedContent = imgNote
				} else {
					persistedContent = persistedContent + "\n" + imgNote
				}
			}
			stepRec.ToolResults = append(stepRec.ToolResults, store.PersistedToolResult{
				ToolCallID:    callID,
				ToolName:      toolName,
				Content:       persistedContent,
				IsError:       isError,
				ToolSeq:       toolSeq,
				OverflowRefID: extractExistingOverflowRefID(persistedContent),
			})
		}

		for idx, tc := range calls {
			if ctx.Err() != nil {
				return nil, nil, true
			}

			// Step 0 (P0-6): Normalize provider-prefixed, cased, or aliased tool names before self-heal/repair.
			if catalog != nil {
				if resolvedName, nameChanged := ResolveToolName(tc.Name, catalog); nameChanged {
					tc.Name = resolvedName
					// Keep the preceding assistant message's ToolCall.Name consistent with ToolResult.Name.
					for mi := len(messages) - 1; mi >= 0; mi-- {
						if messages[mi].Role == llm.RoleAssistant && len(messages[mi].ToolCalls) > 0 {
							updatedCalls := append([]llm.ToolCall(nil), messages[mi].ToolCalls...)
							for ci := range updatedCalls {
								if updatedCalls[ci].ID == tc.ID {
									updatedCalls[ci].Name = resolvedName
								}
							}
							messages[mi].ToolCalls = updatedCalls
							break
						}
					}
					for ci := range stepRec.ToolCalls {
						if stepRec.ToolCalls[ci].ID == tc.ID {
							stepRec.ToolCalls[ci].Name = resolvedName
						}
					}
				}
			}

			// Self-Healing Deferred Call: if lazyMode is active and NOT frozen (Owner Option A #5:
			// 32K freeze suppresses implicit self-heal expansion while allowing explicit tool_search),
			// silently activate the valid catalog tool + companions (max 1 per tool per turn).
			if lazyMode && catalog != nil && !activeToolSet[tc.Name] {
				if _, existsInCatalog := catalog.ByID[tc.Name]; existsInCatalog {
					if execCtx.FreezeToolExpansion {
						usedInTurn[tc.Name] = true
						frozenContent := fmt.Sprintf(`{"error":"tool_not_loaded","tool":%q,"instruction":"当前长对话已冻结自动工具展开以保护缓存。如需使用工具 %s，请先显式调用 tool_search 加载它。"}`, tc.Name, tc.Name)
						appendMessage(llm.ChatMessage{
							Role: llm.RoleTool,
							ToolResult: &llm.ToolResult{
								CallID:  tc.ID,
								Name:    tc.Name,
								Content: frozenContent,
								IsError: true,
							},
						})
						recordPersistedResult(tc.ID, tc.Name, frozenContent, true, 0, nextToolSeq)
						continue
					}
					if !selfHealedTools[tc.Name] {
						selfHealedTools[tc.Name] = true
						expanded := catalog.ExpandCompanions([]string{tc.Name})
						appendLoadedUnique(expanded)
						refreshActiveTools()
						healContent := fmt.Sprintf(`{"self_healed":true,"loaded_tools":%s,"instruction":"工具 %s 的完整参数 Schema 已自动加载完毕，请根据已加载的 Schema 重新调用它。"}`, mustMarshalStrings(expanded), tc.Name)
						appendMessage(llm.ChatMessage{
							Role: llm.RoleTool,
							ToolResult: &llm.ToolResult{
								CallID:  tc.ID,
								Name:    tc.Name,
								Content: healContent,
								IsError: false,
							},
						})
						recordPersistedResult(tc.ID, tc.Name, healContent, false, 0, nextToolSeq)
						continue
					}
				}
			}

			// Step 1: Deterministic toolCallRepair BEFORE inspection and execution.
			var toolSchema map[string]any
			var desc ToolDescriptor
			var hasDesc bool
			if catalog != nil {
				desc, hasDesc = catalog.ByID[tc.Name]
				if hasDesc {
					toolSchema = desc.Definition.InputSchema
				}
			}
			repaired, _, repErr := RepairToolCallArguments(tc.Arguments, toolSchema)
			if repErr != nil {
				usedInTurn[tc.Name] = true
				errContent := fmt.Sprintf("工具 %s 的参数不是合法的 JSON 对象（%v）。请严格按照该工具的参数 Schema 重新生成合法 JSON 参数后再调用。", tc.Name, repErr)
				if tripped, _ := loopBreaker.Record(tc.Name, tc.Arguments, errContent, true); tripped {
					forceFinalStep = true
					errContent = errContent + "\n\n[系统熔断提示：你已连续 3 次以完全相同的参数调用该工具并获得相同结果。请停止继续调用工具，直接基于现有信息向用户作答或说明卡点。]"
				}
				appendMessage(llm.ChatMessage{
					Role: llm.RoleTool,
					ToolResult: &llm.ToolResult{
						CallID:  tc.ID,
						Name:    tc.Name,
						Content: errContent,
						IsError: true,
					},
				})
				recordPersistedResult(tc.ID, tc.Name, errContent, true, 0, nextToolSeq)
				continue
			}
			tc.Arguments = repaired

			insp := e.registry.Inspect(ctx, execCtx, tc)

			// Mandatory precheck short-circuit (e.g. V2.4-C file_write/file_edit dry_run_diff failure):
			// return structured error directly to the model without emitting an invalid confirmation card.
			if strings.TrimSpace(insp.PrecheckError) != "" {
				usedInTurn[tc.Name] = true
				precheckMsg := strings.TrimSpace(insp.PrecheckError)
				if tripped, _ := loopBreaker.Record(tc.Name, tc.Arguments, precheckMsg, true); tripped {
					forceFinalStep = true
					precheckMsg = precheckMsg + "\n\n[系统熔断提示：你已连续 3 次以完全相同的参数调用该工具并获得相同结果。请停止继续调用工具，直接基于现有信息向用户作答或说明卡点。]"
				}
				appendMessage(llm.ChatMessage{
					Role: llm.RoleTool,
					ToolResult: &llm.ToolResult{
						CallID:  tc.ID,
						Name:    tc.Name,
						Content: precheckMsg,
						IsError: true,
					},
				})
				recordPersistedResult(tc.ID, tc.Name, precheckMsg, true, 0, nextToolSeq)
				continue
			}

			// PM-6: L2_WRITE same_tool remember-for-turn allowance (strictly single-run, interactive only,
			// NEVER L3_EXEC / destructive, NEVER shell_exec, NEVER scheduled/unattended).
			l2Remembered := false
			if insp.RequiresApproval {
				isDestructive := insp.RiskLevel == protocol.ToolApprovalRiskDestructive || (hasDesc && desc.RiskLevel == RiskL3Exec) || tc.Name == "shell_exec"
				if !isDestructive && !execCtx.Unattended && !execCtx.IsScheduled && tc.Name != "shell_exec" && execCtx.AllowedTurnToolID != "" && execCtx.AllowedTurnToolID == tc.Name {
					l2Remembered = true
				} else {
					risk := insp.RiskLevel
					if risk == "" {
						risk = protocol.ToolApprovalRiskWrite
					}
					var remaining []llm.ToolCall
					if idx+1 < len(calls) {
						remaining = append([]llm.ToolCall(nil), calls[idx+1:]...)
					}
					// Clear any active Shimmer status right before handing off to confirmation card.
					emitStatus("")
					execTarget := insp.ExecutionTarget
					if execTarget == "" && hasDesc && desc.Target == ExecutionTargetClient {
						execTarget = string(ExecutionTargetClient)
					}
					if execTarget == "" {
						execTarget = string(ExecutionTargetServer)
					}
					clientInstID := insp.ClientInstanceID
					if clientInstID == "" && execTarget == string(ExecutionTargetClient) {
						clientInstID = execCtx.ClientInstanceID
					}
					return &PendingApproval{
						SourceKey:                 insp.SourceKey,
						ServiceLabel:              insp.ServiceLabel,
						ToolCall:                  tc,
						RemainingToolCalls:        remaining,
						HumanTitle:                insp.HumanTitle,
						HumanFields:               insp.HumanFields,
						RiskLevel:                 risk,
						ExecutionTarget:           execTarget,
						ClientInstanceID:          clientInstID,
						DiffPreview:               insp.DiffPreview,
						RevealPath:                insp.RevealPath,
						UIMeta:                    insp.UIMeta,
						SystemPrefix:              req.SystemPrefix,
						SystemDynamic:             req.SystemDynamic,
						Messages:                  append([]llm.ChatMessage(nil), messages...),
						PrefixContent:             fullText.String(),
						StepsUsed:                 stepNum,
						MaxSteps:                  maxSteps,
						LoadedTools:               append([]string(nil), loadedTools...),
						SegmentID:                 execCtx.SegmentID,
						ToolOutputsClearedThrough: currentWatermark,
						ToolClearMarks:            append([]store.ToolClearMark(nil), toolClearMarks...),
						ToolSteps:                 append([]store.MessageToolStep(nil), toolSteps...),
						MessageSeqs:               append([]int64(nil), messageSeqs...),
						NextToolSeq:               nextToolSeq,
						FreezeToolExpansion:       execCtx.FreezeToolExpansion,
						CompactionState:           req.CompactionState,
						Timezone:                  execCtx.Timezone,
					}, nil, false
				}
			}

			usedInTurn[tc.Name] = true

			capsuleMode := insp.CapsuleMode
			if capsuleMode == "" && hasDesc {
				capsuleMode = desc.CapsuleMode
			}
			if l2Remembered {
				capsuleMode = CapsuleModeReceipt
			}
			if capsuleMode == "" {
				capsuleMode = inferCapsuleMode(tc.Name, RiskL1Read)
			}

			riskStr := string(desc.RiskLevel)
			if riskStr == "" {
				riskStr = string(RiskL1Read)
			}
			runningLabel := insp.RunningLabel
			if runningLabel == "" {
				runningLabel = insp.DisplayStatus
			}
			if runningLabel == "" && hasDesc {
				runningLabel = desc.RunningLabel
			}
			actionLabel := insp.ActionLabel
			if actionLabel == "" && hasDesc {
				actionLabel = desc.ActionLabel
			}
			sourceKey := insp.SourceKey
			if sourceKey == "" && hasDesc {
				sourceKey = desc.SourceKey
			}

			// V2.4.1 fallback status: if the model did not emit <fairy_status> in this step,
			// synthesize a natural, sanitized Chinese status line (keeping PM-1 memory_upsert/forget silent).
			if !stepEmittedLLMStatus && !IsSilentStatusTool(tc.Name) {
				if fallbackStatus := SynthesizeToolStatus(tc.Name, tc.Arguments, desc, insp); fallbackStatus != "" {
					emitStatus(fallbackStatus)
				}
			}

			suppressToolSSE := tc.Name == "memory_upsert" || tc.Name == "memory_forget" || tc.Name == "tool_search" || tc.Name == "approval_decide" || tc.Name == "ask_user_question" || tc.Name == "todo_write" || tc.Name == "ui_chart" || tc.Name == "ui_widget" || tc.Name == ToolNameSearchConversations
			if !suppressToolSSE {
				stepCounter++
				var inputMap map[string]any
				_ = json.Unmarshal(tc.Arguments, &inputMap)
				emit(protocol.SSEEventToolStart, protocol.SSEToolStartPayload{
					CallID:        tc.ID,
					ToolName:      tc.Name,
					SourceKey:     sourceKey,
					DisplayStatus: insp.DisplayStatus,
					RiskLevel:     riskStr,
					CapsuleMode:   capsuleMode,
					RunningLabel:  runningLabel,
					ActionLabel:   actionLabel,
					StepIndex:     stepCounter,
					Input:         inputMap,
				})
			}

			start := time.Now()
			callTimeout := computeToolCallTimeout(tc.Name, tc.Arguments, toolTimeout)
			toolCtx, cancelTool := context.WithTimeout(ctx, callTimeout)
			_, res, execErr := e.registry.Execute(toolCtx, execCtx, tc)
			cancelTool()
			durMs := time.Since(start).Milliseconds()
			if res.DurationMs > 0 {
				durMs = res.DurationMs
			}

			if execErr != nil && !res.IsError {
				res.IsError = true
				if res.Content == "" {
					if errors.Is(execErr, context.DeadlineExceeded) {
						res.Content = fmt.Sprintf("tool %q timed out after %s", tc.Name, toolTimeout)
					} else {
						res.Content = execErr.Error()
					}
				}
			}

			if len(res.PendingQuestions) > 0 && !res.IsError && execErr == nil {
				var remaining []llm.ToolCall
				if idx+1 < len(calls) {
					remaining = append([]llm.ToolCall(nil), calls[idx+1:]...)
				}
				emitStatus("")
				return nil, &PendingQuestion{
					ToolCall:                  tc,
					RemainingToolCalls:        remaining,
					Questions:                 res.PendingQuestions,
					SystemPrefix:              req.SystemPrefix,
					SystemDynamic:             req.SystemDynamic,
					Messages:                  append([]llm.ChatMessage(nil), messages...),
					PrefixContent:             fullText.String(),
					StepsUsed:                 stepNum,
					MaxSteps:                  maxSteps,
					LoadedTools:               append([]string(nil), loadedTools...),
					SegmentID:                 execCtx.SegmentID,
					ToolOutputsClearedThrough: currentWatermark,
					ToolClearMarks:            append([]store.ToolClearMark(nil), toolClearMarks...),
					ToolSteps:                 append([]store.MessageToolStep(nil), toolSteps...),
					MessageSeqs:               append([]int64(nil), messageSeqs...),
					NextToolSeq:               nextToolSeq,
					FreezeToolExpansion:       execCtx.FreezeToolExpansion,
					CompactionState:           req.CompactionState,
					Timezone:                  execCtx.Timezone,
				}, false
			}

			if len(res.UIBlocks) > 0 {
				uiBlocks = append(uiBlocks, res.UIBlocks...)
				for _, blk := range res.UIBlocks {
					emit(protocol.SSEEventUIBlockAdded, protocol.SSEUIBlockAddedPayload{
						MessageID: execCtx.AssistantMessageID,
						Block:     blk,
					})
				}
				if req.OnUIBlocksChanged != nil {
					req.OnUIBlocksChanged(ctx, append([]protocol.UIBlockDTO(nil), uiBlocks...))
				}
			}

			if res.HasTodoUpdate {
				todoItems = append([]protocol.TodoItemDTO(nil), res.TodoItems...)
				emit(protocol.SSEEventTodoUpdated, protocol.SSETodoUpdatedPayload{
					MessageID: execCtx.AssistantMessageID,
					Items:     todoItems,
				})
				if req.OnTodoItemsChanged != nil {
					req.OnTodoItemsChanged(ctx, append([]protocol.TodoItemDTO(nil), todoItems...))
				}
			}

			// Owner Option A #5: Explicit tool_search activations are ALWAYS allowed to tail-append
			// into loaded_tools (and persist immediately via OnLoadedToolsChanged), even when
			// FreezeToolExpansion is active (only implicit self-heal expansion is frozen).
			if len(res.ActivatedToolIDs) > 0 && lazyMode {
				if appendLoadedUnique(res.ActivatedToolIDs) {
					refreshActiveTools()
				}
			}

			// Preserve full pre-truncation tool output for accurate loopBreaker hashing (B-P1-5).
			rawResultContent := res.Content

			// 30KB UTF-8 rune-safe 30/70 head/tail truncation + OverflowStore persistence
			// (skip read_tool_overflow itself so reading slices never recursively overflows).
			// Self-budgeted read-only tools with Skip3070Truncate bypass 30/70 truncation while remaining
			// bounded by the absolute 32,000-rune safety ceiling; res.Images is never modified.
			if tc.Name != "read_tool_overflow" && res.Content != "" {
				if res.Skip3070Truncate {
					if utf8.RuneCountInString(res.Content) > AbsoluteMaxToolOutputRunes {
						res.Content = TruncateToolOutputPreservingFooter(res.Content, maxOutputRunes, true)
						res.OutputTruncated = true
					}
				} else if _, wouldTrunc, _ := TruncateToolOutput3070(res.Content, maxOutputRunes, ""); wouldTrunc {
					refID := ""
					if overflowMgr != nil && execCtx.UserID != "" {
						if rid, oErr := overflowMgr.StoreOverflow(ctx, execCtx.UserID, execCtx.BotID, tc.Name, res.Content); oErr == nil {
							refID = rid
						}
					}
					truncatedContent, _, _ := TruncateToolOutput3070(res.Content, maxOutputRunes, refID)
					res.Content = truncatedContent
					res.OutputTruncated = true
				}
			}

			for _, me := range res.MemoryEvents {
				memoryEvents = append(memoryEvents, me)
				emit(protocol.SSEEventMemoryEvent, me)
			}

			addedCitations := mergeCitations(res.Citations)

			// Allow provider result to override capsule metadata (e.g., L2 receipt).
			if res.CapsuleMode != "" && !l2Remembered {
				capsuleMode = res.CapsuleMode
			}
			if res.RunningLabel != "" {
				runningLabel = res.RunningLabel
			}
			if res.ActionLabel != "" {
				actionLabel = res.ActionLabel
			}

			succeeded := !res.IsError && execErr == nil
			if !suppressToolSSE {
				emit(protocol.SSEEventToolEnd, protocol.SSEToolEndPayload{
					CallID:          tc.ID,
					ToolName:        tc.Name,
					SourceKey:       sourceKey,
					Succeeded:       succeeded,
					Summary:         res.Summary,
					DurationMs:      durMs,
					ExitCode:        res.ExitCode,
					RiskLevel:       riskStr,
					CapsuleMode:     capsuleMode,
					RunningLabel:    runningLabel,
					ActionLabel:     actionLabel,
					StepIndex:       stepCounter,
					LinesAdded:      res.LinesAdded,
					LinesRemoved:    res.LinesRemoved,
					DiffPreview:     res.DiffPreview,
					OutputPreview:   res.OutputPreview,
					OutputTruncated: res.OutputTruncated,
					RevealPath:      res.RevealPath,
					Citations:       addedCitations,
				})
			}
			// V2.4.1: Only persist transparent write/modify/exec receipts (capsule_mode="receipt") in messages.tool_traces.
			// Read-only tools leave zero persisted capsule/trace rows (web_search citations are persisted in messages.citations).
			if capsuleMode == CapsuleModeReceipt {
				toolTraces = append(toolTraces, protocol.ToolTraceDTO{
					CallID:          tc.ID,
					ToolName:        tc.Name,
					SourceKey:       sourceKey,
					RiskLevel:       riskStr,
					CapsuleMode:     capsuleMode,
					RunningLabel:    runningLabel,
					ActionLabel:     actionLabel,
					StepIndex:       stepCounter,
					Succeeded:       succeeded,
					Summary:         res.Summary,
					DurationMs:      durMs,
					ExitCode:        res.ExitCode,
					LinesAdded:      res.LinesAdded,
					LinesRemoved:    res.LinesRemoved,
					DiffPreview:     res.DiffPreview,
					OutputPreview:   res.OutputPreview,
					OutputTruncated: res.OutputTruncated,
					RevealPath:      res.RevealPath,
				})
			}

			// 3-consecutive-repeat loop circuit breaker (hashes full pre-truncation result).
			if tripped, _ := loopBreaker.Record(tc.Name, tc.Arguments, rawResultContent, res.IsError); tripped {
				forceFinalStep = true
				res.Content = res.Content + "\n\n[系统熔断提示：你已连续 3 次以完全相同的参数调用该工具并获得相同结果。请停止继续调用工具，直接基于现有信息向用户作答或说明卡点。]"
			}

			appendMessage(llm.ChatMessage{
				Role: llm.RoleTool,
				ToolResult: &llm.ToolResult{
					CallID:  tc.ID,
					Name:    tc.Name,
					Content: res.Content,
					IsError: res.IsError,
					Images:  res.Images,
				},
			})
			recordPersistedResult(tc.ID, tc.Name, res.Content, res.IsError, len(res.Images), nextToolSeq)
		}
		return nil, nil, false
	}

	stepsRun := startStep - 1

	// If resuming from a paused approval/question step that had trailing tool calls, drain them first.
	if len(req.PendingToolCalls) > 0 && e.registry != nil {
		pending, pendingQ, canceled := executeToolBatch(stepsRun, "", req.PendingToolCalls, false, true)
		if canceled {
			return buildStoppedResult(fullText.String(), memoryEvents, toolTraces, toolSteps, citations, uiBlocks, todoItems, loadedTools, toolClearMarks, lastPromptInputTokens, lastPromptEstTokens, totalUsage, totalCost, stepsRun), nil
		}
		if pending != nil {
			return TurnResult{
				Content:                   fullText.String(),
				Status:                    protocol.MessageStatusAwaitingApproval,
				MemoryEvents:              memoryEvents,
				ToolTraces:                toolTraces,
				ToolSteps:                 toolSteps,
				Citations:                 citations,
				UIBlocks:                  uiBlocks,
				TodoItems:                 todoItems,
				LoadedTools:               loadedTools,
				ToolOutputsClearedThrough: currentWatermark,
				ToolClearMarks:            toolClearMarks,
				LastPromptInputTokens:     lastPromptInputTokens,
				LastPromptEstTokens:       lastPromptEstTokens,
				MessageSeqs:               append([]int64(nil), messageSeqs...),
				NextToolSeq:               nextToolSeq,
				TotalUsage:                totalUsage,
				TotalCost:                 totalCost,
				Steps:                     stepsRun,
				PendingApproval:           pending,
			}, nil
		}
		if pendingQ != nil {
			return TurnResult{
				Content:                   fullText.String(),
				Status:                    protocol.MessageStatusAwaitingQuestion,
				MemoryEvents:              memoryEvents,
				ToolTraces:                toolTraces,
				ToolSteps:                 toolSteps,
				Citations:                 citations,
				UIBlocks:                  uiBlocks,
				TodoItems:                 todoItems,
				LoadedTools:               loadedTools,
				ToolOutputsClearedThrough: currentWatermark,
				ToolClearMarks:            toolClearMarks,
				LastPromptInputTokens:     lastPromptInputTokens,
				LastPromptEstTokens:       lastPromptEstTokens,
				MessageSeqs:               append([]int64(nil), messageSeqs...),
				NextToolSeq:               nextToolSeq,
				TotalUsage:                totalUsage,
				TotalCost:                 totalCost,
				Steps:                     stepsRun,
				PendingQuestion:           pendingQ,
			}, nil
		}
	}

	for step := startStep; step <= maxSteps; step++ {
		if ctx.Err() != nil {
			return buildStoppedResult(fullText.String(), memoryEvents, toolTraces, toolSteps, citations, uiBlocks, todoItems, loadedTools, toolClearMarks, lastPromptInputTokens, lastPromptEstTokens, totalUsage, totalCost, stepsRun), nil
		}
		stepsRun = step

		// V2.7 PM-719 Multi-Mark Watermark batch micro-folding: fold old tool outputs when approaching
		// 70% soft threshold, keeping latest 3 outputs intact and persisting tool_call_id clear marks.
		if req.FoldToolOutputsV27 != nil {
			foldedMsgs, foldedCount, newWatermark, newMark := req.FoldToolOutputsV27(messages, req.ContextHardBudgetTokens, currentWatermark, messageSeqs, toolClearMarks)
			if foldedCount > 0 {
				messages = foldedMsgs
				if newWatermark > currentWatermark {
					currentWatermark = newWatermark
					if req.OnToolOutputsCleared != nil {
						req.OnToolOutputsCleared(ctx, currentWatermark)
					}
				}
				if newMark != nil && strings.TrimSpace(newMark.ToolCallID) != "" {
					toolClearMarks = append(toolClearMarks, *newMark)
					if len(toolClearMarks) > store.MaxTopicToolClearMarks {
						toolClearMarks = toolClearMarks[len(toolClearMarks)-store.MaxTopicToolClearMarks:]
					}
					if req.OnToolClearMark != nil {
						req.OnToolClearMark(ctx, *newMark)
					}
					if pendingReanchorReason == "" {
						pendingReanchorReason = "watermark_fold"
					}
				}
			}
		} else if req.FoldToolOutputs != nil {
			foldedMsgs, foldedCount, newWatermark := req.FoldToolOutputs(messages, req.ContextHardBudgetTokens, currentWatermark, messageSeqs)
			if foldedCount > 0 {
				messages = foldedMsgs
				if newWatermark > currentWatermark {
					currentWatermark = newWatermark
					if req.OnToolOutputsCleared != nil {
						req.OnToolOutputsCleared(ctx, currentWatermark)
					}
				}
				if pendingReanchorReason == "" {
					pendingReanchorReason = "watermark_fold"
				}
			}
		}

		// V2.7 Section 3.2.5: NEVER clear stepTools during forceFinalStep (clearing tools busts the
		// entire KV prefix). Instead keep tools[] byte-identical, pass ToolChoice="none", append a
		// one-shot convergence hint, and ignore any tool calls returned.
		stepTools := tools
		toolChoice := ""
		if forceFinalStep {
			toolChoice = "none"
			if !forceFinalNoticeAppended {
				forceFinalNoticeAppended = true
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleUser,
					Content: "[系统提示：已达到本轮工具调用上限，请基于已有信息直接用文字回答用户，不要再调用任何工具。]",
				})
			}
		}

		stepFP := ComputePrefixFingerprint(stepTools, req.SystemPrefix, messages)
		divergedAt := "none"
		if req.PrefixDiagCache != nil {
			if prevFP, ok := req.PrefixDiagCache.Get(execCtx.UserID, execCtx.BotID); ok {
				divergedAt = DiffPrefixFingerprint(prevFP, stepFP)
			}
		}
		stepReanchor := pendingReanchorReason
		pendingReanchorReason = ""
		lastPromptEstTokens = int64(stepFP.EstimatedTokens)

		stream, err := e.provider.Stream(ctx, llm.StreamRequest{
			Model:           execCtx.Model,
			SystemPrefix:    req.SystemPrefix,
			SystemDynamic:   req.SystemDynamic,
			CacheKey:        cacheKey,
			Tools:           stepTools,
			ToolChoice:      toolChoice,
			SupportsCaching: execCtx.Model.SupportsCaching,
			Messages:        messages,
			MaxTokens:       execCtx.Model.MaxOutputTokens,
		})
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				pendingPDFCompatModelKey = ""
				return buildStoppedResult(fullText.String(), memoryEvents, toolTraces, toolSteps, citations, uiBlocks, todoItems, loadedTools, toolClearMarks, lastPromptInputTokens, lastPromptEstTokens, totalUsage, totalCost, stepsRun), nil
			}
			// PM D1: If Track B retry itself failed, NEVER write ParamNativePDFUnsupported to CompatStore.
			if pendingPDFCompatModelKey != "" {
				pendingPDFCompatModelKey = ""
			} else if handled, retry, earlyRes := tryNativePDFFallback(err, stepsRun, false, 0); handled {
				if earlyRes != nil {
					return *earlyRes, nil
				}
				if retry {
					step--
					continue
				}
			}
			// P2-2: Single emergency token-limit recovery (aggressively fold old tool outputs + drop retrieved_context).
			if !tokenLimitRetried && llm.IsTokenLimitError(err) && step < maxSteps {
				tokenLimitRetried = true
				trimmedMsgs, newWM, slimmed := emergencySlimMessagesForTokenLimit(ctx, messages, messageSeqs, currentWatermark, overflowMgr, execCtx.UserID, execCtx.BotID)
				if slimmed {
					messages = trimmedMsgs
					pendingReanchorReason = "token_limit_recovery"
					if newWM > currentWatermark {
						currentWatermark = newWM
						if req.OnToolOutputsCleared != nil {
							req.OnToolOutputsCleared(ctx, currentWatermark)
						}
					}
					continue
				}
			}
			emit(protocol.SSEEventError, buildSSEErrorPayload(err))
			return TurnResult{
				Content:               fullText.String(),
				Status:                protocol.MessageStatusFailed,
				MemoryEvents:          memoryEvents,
				ToolTraces:            toolTraces,
				ToolSteps:             toolSteps,
				Citations:             citations,
				UIBlocks:              uiBlocks,
				TodoItems:             todoItems,
				LoadedTools:           loadedTools,
				ToolClearMarks:        toolClearMarks,
				LastPromptInputTokens: lastPromptInputTokens,
				LastPromptEstTokens:   lastPromptEstTokens,
				TotalUsage:            totalUsage,
				TotalCost:             totalCost,
				Steps:                 stepsRun,
			}, err
		}

		var (
			stepText           strings.Builder
			toolCalls          []llm.ToolCall
			stepReasoningItems []llm.ReasoningItem
			stepUsage          llm.TokenUsage
			streamErr          error
			emittedLLMStatus   bool
		)

		statusParser := NewStatusTagParser(
			hasVisibleBody,
			func(delta string) {
				if delta == "" {
					return
				}
				stepText.WriteString(delta)
				fullText.WriteString(delta)
				deltaSeq++
				emit(protocol.SSEEventDelta, protocol.SSEDeltaPayload{
					Text: delta,
					Seq:  deltaSeq,
				})
			},
			func(statusText string) {
				emittedLLMStatus = true
				emitStatus(statusText)
			},
		)
		statusParser.SetSilentIfNoChange(execCtx.SilentIfNoChange)
		statusParser.SetOnNotification(func(summary string) {
			if summary != "" {
				notificationSummary = summary
			}
		})

		for chunk := range stream {
			if chunk.Err != nil {
				streamErr = chunk.Err
				break
			}
			if chunk.Delta != "" {
				statusParser.Feed(chunk.Delta)
			}
			if chunk.ToolCall != nil {
				toolCalls = append(toolCalls, *chunk.ToolCall)
			}
			if chunk.ReasoningItem != nil && strings.TrimSpace(chunk.ReasoningItem.EncryptedContent) != "" {
				stepReasoningItems = append(stepReasoningItems, *chunk.ReasoningItem)
			}
			if chunk.Usage != nil {
				stepUsage = *chunk.Usage
			}
		}
		statusParser.Flush()
		hasVisibleBody = statusParser.HasVisibleBody()
		if s := statusParser.NotificationSummary(); s != "" {
			notificationSummary = s
		}
		stepSuppressed = statusParser.SuppressedNoOutput()

		if ctx.Err() != nil {
			pendingPDFCompatModelKey = ""
			if stepUsage.IsZero() && stepText.Len() > 0 {
				stepUsage.InputTokens = estimateRequestInputTokens(req.SystemPrefix, messages)
				stepUsage.OutputTokens = int64(store.EstimateTokens(stepText.String()))
			}
			recordStepUsage(stepUsage)
			if measured := stepUsage.InputTokens + stepUsage.CacheWriteTokens + stepUsage.CacheReadTokens; measured > 0 {
				lastPromptInputTokens = measured
			}
			LogStepKVCacheMetrics(execCtx.UserID, execCtx.BotID, execCtx.RunID, step, execCtx.Model, stepUsage, stepFP, divergedAt, stepReanchor, req.CompactionState, execCtx.FreezeToolExpansion)
			if req.PrefixDiagCache != nil {
				req.PrefixDiagCache.Set(execCtx.UserID, execCtx.BotID, stepFP)
			}
			return buildStoppedResult(fullText.String(), memoryEvents, toolTraces, toolSteps, citations, uiBlocks, todoItems, loadedTools, toolClearMarks, lastPromptInputTokens, lastPromptEstTokens, totalUsage, totalCost, stepsRun), nil
		}

		// Handle streaming runaway tool arguments: 1 silent retry, 2nd triggers circuit break -> direct final answer.
		if streamErr != nil && errors.Is(streamErr, llm.ErrRunawayToolArgs) {
			recordStepUsage(stepUsage)
			runawayRetries++
			var rErr *llm.RunawayToolArgsError
			toolHint := ""
			sampleHint := ""
			if errors.As(streamErr, &rErr) {
				if strings.TrimSpace(rErr.ToolName) != "" {
					toolHint = fmt.Sprintf("（工具：%s）", strings.TrimSpace(rErr.ToolName))
				}
				if strings.TrimSpace(rErr.RepeatedSample) != "" {
					sampleHint = fmt.Sprintf("，检测到重复片段 %q", strings.TrimSpace(rErr.RepeatedSample))
				}
			}
			noRepeatHint := ""
			if partial := strings.TrimSpace(stepText.String()); partial != "" {
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleAssistant,
					Content: partial,
				})
				noRepeatHint = "不要重复前文已输出的内容，直接"
			}
			if runawayRetries == 1 && step < maxSteps {
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleUser,
					Content: fmt.Sprintf("[系统提示：上一次工具调用参数%s出现重复复读已被自动中止%s。请%s精简参数避免重复后重新调用，或直接回答用户。]", toolHint, sampleHint, noRepeatHint),
				})
				continue
			}
			if step < maxSteps && !forceFinalStep {
				forceFinalStep = true
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleUser,
					Content: fmt.Sprintf("[系统熔断提示：工具调用参数%s多次复读异常已熔断。请停止调用工具，%s用简洁清晰的文字回复用户。]", toolHint, noRepeatHint),
				})
				continue
			}
			emit(protocol.SSEEventError, protocol.SSEErrorPayload{
				Code:      protocol.ErrInternal,
				Message:   "工具调用参数生成异常已中止，请重试或精简请求。",
				Retryable: true,
			})
			return TurnResult{
				Content:                   fullText.String(),
				Status:                    protocol.MessageStatusFailed,
				MemoryEvents:              memoryEvents,
				ToolTraces:                toolTraces,
				Citations:                 citations,
				UIBlocks:                  uiBlocks,
				TodoItems:                 todoItems,
				LoadedTools:               loadedTools,
				ToolOutputsClearedThrough: currentWatermark,
				TotalUsage:                totalUsage,
				TotalCost:                 totalCost,
				Steps:                     stepsRun,
			}, streamErr
		}

		// Handle cut-off tool call (EOF or max_tokens): 1 silent recovery retry, then force clean convergence.
		if streamErr != nil && errors.Is(streamErr, llm.ErrCutoffToolCall) {
			recordStepUsage(stepUsage)
			cutoffRetries++
			var cErr *llm.CutoffToolCallError
			toolHint := ""
			if errors.As(streamErr, &cErr) && strings.TrimSpace(cErr.ToolName) != "" {
				toolHint = fmt.Sprintf("（工具：%s）", strings.TrimSpace(cErr.ToolName))
			}
			noRepeatHint := ""
			if partial := strings.TrimSpace(stepText.String()); partial != "" {
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleAssistant,
					Content: partial,
				})
				noRepeatHint = "不要重复前文已输出内容，直接"
			}
			if cutoffRetries == 1 && step < maxSteps {
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleUser,
					Content: fmt.Sprintf("[系统提示：上一次工具调用%s在输出中途被截断（参数未闭合）。请%s缩短单次工具参数或拆分为更小步骤重试。]", toolHint, noRepeatHint),
				})
				continue
			}
			if step < maxSteps && !forceFinalStep {
				forceFinalStep = true
				appendMessage(llm.ChatMessage{
					Role:    llm.RoleUser,
					Content: fmt.Sprintf("[系统提示：工具调用%s连续被截断。请%s基于当前已有信息向用户作答，不要再发起工具调用。]", toolHint, noRepeatHint),
				})
				continue
			}
		}

		// P2-2: Single emergency token-limit recovery if stream failed before producing visible output.
		if streamErr != nil && !tokenLimitRetried && stepText.Len() == 0 && llm.IsTokenLimitError(streamErr) && step < maxSteps {
			pendingPDFCompatModelKey = ""
			recordStepUsage(stepUsage)
			tokenLimitRetried = true
			trimmedMsgs, newWM, slimmed := emergencySlimMessagesForTokenLimit(ctx, messages, messageSeqs, currentWatermark, overflowMgr, execCtx.UserID, execCtx.BotID)
			if slimmed {
				messages = trimmedMsgs
				if newWM > currentWatermark {
					currentWatermark = newWM
					if req.OnToolOutputsCleared != nil {
						req.OnToolOutputsCleared(ctx, currentWatermark)
					}
				}
				continue
			}
		}

		if streamErr != nil {
			// Same-turn native PDF fallback for HTTP 200 SSE first-frame errors before any visible output.
			if pendingPDFCompatModelKey != "" {
				// PM D1: Track B retry failed with a stream error -> do NOT pollute CompatStore.
				pendingPDFCompatModelKey = ""
			} else if handled, retry, earlyRes := tryNativePDFFallback(streamErr, stepsRun, stepText.Len() > 0, len(toolCalls)); handled {
				if earlyRes != nil {
					return *earlyRes, nil
				}
				if retry {
					step--
					continue
				}
			}
			recordStepUsage(stepUsage)
			if measured := stepUsage.InputTokens + stepUsage.CacheWriteTokens + stepUsage.CacheReadTokens; measured > 0 {
				lastPromptInputTokens = measured
			}
			LogStepKVCacheMetrics(execCtx.UserID, execCtx.BotID, execCtx.RunID, step, execCtx.Model, stepUsage, stepFP, divergedAt, stepReanchor, req.CompactionState, execCtx.FreezeToolExpansion)
			emit(protocol.SSEEventError, buildSSEErrorPayload(streamErr))
			return TurnResult{
				Content:               fullText.String(),
				Status:                protocol.MessageStatusFailed,
				MemoryEvents:          memoryEvents,
				ToolTraces:            toolTraces,
				ToolSteps:             toolSteps,
				Citations:             citations,
				UIBlocks:              uiBlocks,
				TodoItems:             todoItems,
				LoadedTools:           loadedTools,
				ToolClearMarks:        toolClearMarks,
				LastPromptInputTokens: lastPromptInputTokens,
				LastPromptEstTokens:   lastPromptEstTokens,
				TotalUsage:            totalUsage,
				TotalCost:             totalCost,
				Steps:                 stepsRun,
			}, streamErr
		}

		// PM D1 delayed negative cache write: Track B fallback retry succeeded with a clean stream,
		// confirming the earlier 4xx/SSE error was genuinely native PDF rejection (not auth/quota/rate-limit).
		if pendingPDFCompatModelKey != "" {
			markNativePDFUnsupported(pendingPDFCompatModelKey)
			pendingPDFCompatModelKey = ""
		}

		recordStepUsage(stepUsage)
		if measured := stepUsage.InputTokens + stepUsage.CacheWriteTokens + stepUsage.CacheReadTokens; measured > 0 {
			lastPromptInputTokens = measured
		}
		LogStepKVCacheMetrics(execCtx.UserID, execCtx.BotID, execCtx.RunID, step, execCtx.Model, stepUsage, stepFP, divergedAt, stepReanchor, req.CompactionState, execCtx.FreezeToolExpansion)
		if req.PrefixDiagCache != nil {
			req.PrefixDiagCache.Set(execCtx.UserID, execCtx.BotID, stepFP)
		}

		// Finish if no tool calls or step budget exhausted or forceFinalStep.
		if len(toolCalls) == 0 || step == maxSteps || e.registry == nil || forceFinalStep {
			break
		}

		appendMessage(llm.ChatMessage{
			Role:           llm.RoleAssistant,
			Content:        stepText.String(),
			ToolCalls:      toolCalls,
			ReasoningItems: stepReasoningItems,
		})

		pending, pendingQ, canceled := executeToolBatch(step, stepText.String(), toolCalls, emittedLLMStatus, false)
		if canceled {
			return buildStoppedResult(fullText.String(), memoryEvents, toolTraces, toolSteps, citations, uiBlocks, todoItems, loadedTools, toolClearMarks, lastPromptInputTokens, lastPromptEstTokens, totalUsage, totalCost, stepsRun), nil
		}
		if pending != nil {
			return TurnResult{
				Content:                   fullText.String(),
				Status:                    protocol.MessageStatusAwaitingApproval,
				MemoryEvents:              memoryEvents,
				ToolTraces:                toolTraces,
				ToolSteps:                 toolSteps,
				Citations:                 citations,
				UIBlocks:                  uiBlocks,
				TodoItems:                 todoItems,
				LoadedTools:               loadedTools,
				ToolOutputsClearedThrough: currentWatermark,
				ToolClearMarks:            toolClearMarks,
				LastPromptInputTokens:     lastPromptInputTokens,
				LastPromptEstTokens:       lastPromptEstTokens,
				MessageSeqs:               append([]int64(nil), messageSeqs...),
				NextToolSeq:               nextToolSeq,
				TotalUsage:                totalUsage,
				TotalCost:                 totalCost,
				Steps:                     stepsRun,
				PendingApproval:           pending,
			}, nil
		}
		if pendingQ != nil {
			return TurnResult{
				Content:                   fullText.String(),
				Status:                    protocol.MessageStatusAwaitingQuestion,
				MemoryEvents:              memoryEvents,
				ToolTraces:                toolTraces,
				ToolSteps:                 toolSteps,
				Citations:                 citations,
				UIBlocks:                  uiBlocks,
				TodoItems:                 todoItems,
				LoadedTools:               loadedTools,
				ToolOutputsClearedThrough: currentWatermark,
				ToolClearMarks:            toolClearMarks,
				LastPromptInputTokens:     lastPromptInputTokens,
				LastPromptEstTokens:       lastPromptEstTokens,
				MessageSeqs:               append([]int64(nil), messageSeqs...),
				NextToolSeq:               nextToolSeq,
				TotalUsage:                totalUsage,
				TotalCost:                 totalCost,
				Steps:                     stepsRun,
				PendingQuestion:           pendingQ,
			}, nil
		}
	}

	hasReceiptTrace := false
	for _, tr := range toolTraces {
		if tr.CapsuleMode == CapsuleModeReceipt {
			hasReceiptTrace = true
			break
		}
	}
	suppressedNoOutput := execCtx.SilentIfNoChange &&
		!hasVisibleBody &&
		strings.TrimSpace(fullText.String()) == "" &&
		len(uiBlocks) == 0 &&
		!hasReceiptTrace &&
		stepSuppressed

	return TurnResult{
		Content:                   fullText.String(),
		Status:                    protocol.MessageStatusCompleted,
		SuppressedNoOutput:        suppressedNoOutput,
		NotificationSummary:       notificationSummary,
		MemoryEvents:              memoryEvents,
		ToolTraces:                toolTraces,
		ToolSteps:                 toolSteps,
		Citations:                 citations,
		UIBlocks:                  uiBlocks,
		TodoItems:                 todoItems,
		LoadedTools:               loadedTools,
		ToolOutputsClearedThrough: currentWatermark,
		ToolClearMarks:            toolClearMarks,
		LastPromptInputTokens:     lastPromptInputTokens,
		LastPromptEstTokens:       lastPromptEstTokens,
		MessageSeqs:               append([]int64(nil), messageSeqs...),
		NextToolSeq:               nextToolSeq,
		TotalUsage:                totalUsage,
		TotalCost:                 totalCost,
		Steps:                     stepsRun,
	}, nil
}

func buildSSEErrorPayload(err error) any {
	if err == nil {
		return protocol.SSEErrorPayload{
			Code:      protocol.ErrInternal,
			Message:   "internal error",
			Retryable: true,
		}
	}
	var rlErr *llm.RateLimitError
	if errors.As(err, &rlErr) {
		return store.SSEErrorPayloadV25{
			SSEErrorPayload: protocol.SSEErrorPayload{
				Code:      protocol.ErrRateLimited,
				Message:   rlErr.Error(),
				Retryable: true,
			},
			RateLimited:  true,
			RetryAfterAt: rlErr.RetryAfterAt,
		}
	}
	if llm.IsRateLimitText(err.Error()) {
		return store.SSEErrorPayloadV25{
			SSEErrorPayload: protocol.SSEErrorPayload{
				Code:      protocol.ErrRateLimited,
				Message:   err.Error(),
				Retryable: true,
			},
			RateLimited:  true,
			RetryAfterAt: llm.ParseRateLimitRetryAfter(err.Error(), time.Now().UTC()),
		}
	}
	return protocol.SSEErrorPayload{
		Code:      protocol.ErrInternal,
		Message:   err.Error(),
		Retryable: true,
	}
}

// extractExistingOverflowRefID extracts an existing ref_id=ovf_... marker from an already-truncated
// tool output so emergency slimming reuses the original full overflow blob rather than overwriting it.
func extractExistingOverflowRefID(s string) string {
	const prefix = "ref_id="
	idx := strings.Index(s, prefix)
	if idx < 0 {
		return ""
	}
	rest := s[idx+len(prefix):]
	if !strings.HasPrefix(rest, "ovf_") {
		return ""
	}
	end := 0
	for end < len(rest) {
		c := rest[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			end++
			continue
		}
		break
	}
	if end <= len("ovf_") {
		return ""
	}
	return rest[:end]
}

func computePromptCacheKey(userID, botID string) string {
	u := strings.TrimSpace(userID)
	b := strings.TrimSpace(botID)
	if u == "" && b == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("fairy:v2.7:" + u + ":" + b))
	return "fairy_" + hex.EncodeToString(sum[:12])
}

// emergencySlimMessagesForTokenLimit aggressively folds older tool outputs (keeping only the latest 1)
// and drops <retrieved_context> recall blocks for a single emergency retry after upstream token overflow (P2-2).
func emergencySlimMessagesForTokenLimit(
	ctx context.Context,
	messages []llm.ChatMessage,
	messageSeqs []int64,
	currentWatermark int64,
	overflowMgr *OverflowManager,
	userID, botID string,
) ([]llm.ChatMessage, int64, bool) {
	out := append([]llm.ChatMessage(nil), messages...)
	newWM := currentWatermark
	slimmed := false

	var toolIndices []int
	for i, m := range out {
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			toolIndices = append(toolIndices, i)
		}
	}
	if len(toolIndices) > 1 {
		for _, idx := range toolIndices[:len(toolIndices)-1] {
			tr := out[idx].ToolResult
			if tr == nil || len(tr.Images) > 0 || strings.HasPrefix(strings.TrimSpace(tr.Content), "[旧工具输出已折叠：") {
				continue
			}
			rc := utf8.RuneCountInString(tr.Content)
			if rc < 200 {
				continue
			}
			refID := extractExistingOverflowRefID(tr.Content)
			if refID == "" && overflowMgr != nil && userID != "" {
				if rid, err := overflowMgr.StoreOverflow(ctx, userID, botID, tr.Name, tr.Content); err == nil {
					refID = rid
				}
			}
			refPart := ""
			if refID != "" {
				refPart = fmt.Sprintf(" · ref_id=%s，如需查看完整原文请调用 read_tool_overflow(ref_id=%q)", refID, refID)
			}
			cp := *tr
			cp.Content = fmt.Sprintf("[旧工具输出已折叠：%s · 原长 %d 字符%s]", tr.Name, rc, refPart)
			out[idx].ToolResult = &cp
			slimmed = true
			if idx < len(messageSeqs) && messageSeqs[idx] > newWM {
				newWM = messageSeqs[idx]
			}
		}
	}

	// Strip <retrieved_context ...>...</retrieved_context> blocks from user messages if present.
	for i, m := range out {
		if m.Role != llm.RoleUser {
			continue
		}
		if stripped, ok := stripRetrievedContextBlock(m.Content); ok {
			out[i].Content = stripped
			slimmed = true
		}
		if len(m.Parts) > 0 {
			partsCopy := append([]llm.ContentPart(nil), m.Parts...)
			partChanged := false
			for pi := range partsCopy {
				if partsCopy[pi].Type == llm.ContentPartText {
					if stripped, ok := stripRetrievedContextBlock(partsCopy[pi].Text); ok {
						partsCopy[pi].Text = stripped
						partChanged = true
					}
				}
			}
			if partChanged {
				out[i].Parts = partsCopy
				slimmed = true
			}
		}
	}

	return out, newWM, slimmed
}

func stripRetrievedContextBlock(s string) (string, bool) {
	start := strings.Index(s, "<retrieved_context")
	if start < 0 {
		return s, false
	}
	const closeTag = "</retrieved_context>"
	end := strings.Index(s[start:], closeTag)
	if end < 0 {
		return s, false
	}
	trimmed := strings.TrimSpace(s[:start] + s[start+end+len(closeTag):])
	return trimmed, true
}

func mustMarshalStrings(xs []string) string {
	b, err := json.Marshal(xs)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func estimateRequestInputTokens(systemPrefix string, messages []llm.ChatMessage) int64 {
	total := int64(store.EstimateTokens(systemPrefix))
	for _, m := range messages {
		if len(m.Parts) > 0 {
			for _, p := range m.Parts {
				switch p.Type {
				case llm.ContentPartText:
					if p.Text != "" {
						total += int64(store.EstimateTokens(p.Text))
					}
				case llm.ContentPartImage:
					if len(p.Data) > 0 {
						total += AgentTokensPerImage
					}
				case llm.ContentPartDocument:
					if len(p.Data) > 0 {
						total += int64(llm.EstimatePDFTokens(p.PageCount))
					}
				}
			}
		} else if m.Content != "" {
			total += int64(store.EstimateTokens(m.Content))
		}
		for _, tc := range m.ToolCalls {
			total += int64(store.EstimateTokens(tc.Name))
			if len(tc.Arguments) > 0 {
				total += int64(store.EstimateTokens(string(tc.Arguments)))
			}
		}
		if m.ToolResult != nil {
			total += int64(store.EstimateTokens(m.ToolResult.Name))
			total += int64(store.EstimateTokens(m.ToolResult.Content))
			for _, img := range m.ToolResult.Images {
				if img.Type == llm.ContentPartImage && len(img.Data) > 0 {
					total += AgentTokensPerImage
				}
			}
		}
	}
	return total
}

func buildStoppedResult(
	content string,
	memEvts []protocol.MemoryEventDTO,
	traces []protocol.ToolTraceDTO,
	toolSteps []store.MessageToolStep,
	citations []protocol.CitationDTO,
	uiBlocks []protocol.UIBlockDTO,
	todoItems []protocol.TodoItemDTO,
	loadedTools []string,
	toolClearMarks []store.ToolClearMark,
	lastPromptInputTokens int64,
	lastPromptEstTokens int64,
	totalUsage llm.TokenUsage,
	totalCost int64,
	steps int,
) TurnResult {
	return TurnResult{
		Content:               content,
		Status:                protocol.MessageStatusStopped,
		EmptyCanceled:         strings.TrimSpace(content) == "",
		MemoryEvents:          memEvts,
		ToolTraces:            traces,
		ToolSteps:             toolSteps,
		Citations:             citations,
		UIBlocks:              uiBlocks,
		TodoItems:             todoItems,
		LoadedTools:           loadedTools,
		ToolClearMarks:        toolClearMarks,
		LastPromptInputTokens: lastPromptInputTokens,
		LastPromptEstTokens:   lastPromptEstTokens,
		TotalUsage:            totalUsage,
		TotalCost:             totalCost,
		Steps:                 steps,
	}
}

func computeToolCallTimeout(toolName string, rawArgs json.RawMessage, base time.Duration) time.Duration {
	if base <= 0 {
		base = DefaultToolCallTimeout
	}
	switch toolName {
	case "shell_exec":
		sec := 60
		if len(rawArgs) > 0 {
			var args struct {
				TimeoutSeconds int `json:"timeout_seconds"`
			}
			if json.Unmarshal(rawArgs, &args) == nil && args.TimeoutSeconds > 0 {
				sec = args.TimeoutSeconds
			}
		}
		if sec > 300 {
			sec = 300
		}
		target := time.Duration(sec)*time.Second + 10*time.Second
		if target > base {
			return target
		}
	case "file_glob", "file_grep", "file_read", "file_write", "file_edit", "screen_capture":
		if 35*time.Second > base {
			return 35 * time.Second
		}
	}
	return base
}

// replaceDocumentPartsWithHandles returns a copy of messages with every inline ContentPartDocument
// replaced by a compact Track B `<attached_file ... />` handle using context.FormatAttachedFileHandle.
func replaceDocumentPartsWithHandles(messages []llm.ChatMessage) ([]llm.ChatMessage, int) {
	if len(messages) == 0 {
		return messages, 0
	}
	out := append([]llm.ChatMessage(nil), messages...)
	replaced := 0
	for mi := range out {
		m := out[mi]
		if len(m.Parts) == 0 {
			continue
		}
		changed := false
		newParts := make([]llm.ContentPart, 0, len(m.Parts))
		remainingBinary := 0
		for _, p := range m.Parts {
			if p.Type == llm.ContentPartDocument && len(p.Data) > 0 {
				changed = true
				replaced++
				var pagePtr *int
				if p.PageCount > 0 {
					pc := p.PageCount
					pagePtr = &pc
				}
				sizeBytes := p.SizeBytes
				if sizeBytes <= 0 {
					sizeBytes = int64(len(p.Data))
				}
				mt := strings.TrimSpace(p.MIMEType)
				if mt == "" {
					mt = protocol.AttachmentMIMEPDF
				}
				handle := llm.FormatAttachedFileHandle(store.Attachment{
					ID:        p.AttachmentID,
					Kind:      protocol.AttachmentKindDocument,
					Filename:  p.Filename,
					MIMEType:  mt,
					SizeBytes: sizeBytes,
					PageCount: pagePtr,
				}, false)
				newParts = append(newParts, llm.ContentPart{
					Type: llm.ContentPartText,
					Text: handle,
				})
				continue
			}
			if (p.Type == llm.ContentPartImage || p.Type == llm.ContentPartDocument) && len(p.Data) > 0 {
				remainingBinary++
			}
			newParts = append(newParts, p)
		}
		if changed {
			var textSegments []string
			for _, p := range newParts {
				if p.Type == llm.ContentPartText && strings.TrimSpace(p.Text) != "" {
					textSegments = append(textSegments, strings.TrimSpace(p.Text))
				}
			}
			joined := strings.Join(textSegments, "\n\n")
			if remainingBinary == 0 {
				m.Parts = nil
				m.Content = joined
			} else {
				m.Parts = newParts
				m.Content = joined
			}
			out[mi] = m
		}
	}
	return out, replaced
}

// truncateToRunesHardCap safely trims s to at most maxRunes Unicode runes without splitting multi-byte UTF-8 sequences.
func truncateToRunesHardCap(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	const notice = "\n...[已触发 32,000 字符绝对安全上限截断]"
	noticeRunes := utf8.RuneCountInString(notice)
	keep := maxRunes - noticeRunes
	if keep <= 0 {
		runes := []rune(s)
		return string(runes[:maxRunes])
	}
	count := 0
	for idx := range s {
		if count == keep {
			return s[:idx] + notice
		}
		count++
	}
	return s
}
