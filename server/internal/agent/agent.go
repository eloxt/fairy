package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultMaxSteps        = 8
	DefaultToolCallTimeout = 20 * time.Second
)

// ExecutionContext carries scoped identity, runtime metadata, and live progress emitter for tool providers.
// Reserved Metadata map enables V2 MCP/connectors and V3+ sandbox/desktop bridges without changing TurnExecutor.
type ExecutionContext struct {
	UserID             string
	BotID              string
	RunID              string
	UserMessageID      string
	AssistantMessageID string
	Model              store.Model
	IsScheduled        bool
	Unattended         bool
	ApprovalTTL        time.Duration
	EmitProgress       func(AgentEvent)
	Metadata           map[string]any
}

type ToolExecutionResult struct {
	Content      string
	IsError      bool
	Summary      string
	MemoryEvents []protocol.MemoryEventDTO
}

// ToolCallInspection describes metadata and write-approval requirements for a tool call.
type ToolCallInspection struct {
	Found            bool
	SourceKey        string
	ServiceLabel     string
	DisplayStatus    string
	RequiresApproval bool
	RiskLevel        protocol.ToolApprovalRiskLevel
	HumanTitle       string
	HumanFields      []protocol.ToolApprovalFieldDTO
}

// ToolProvider plugs tools into TurnExecutor (V1: InternalMemoryToolProvider; V2: MCP/OAuth connectors; V3+: Sandbox).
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
	SystemPrefix       string                          `json:"system_prefix"`
	Messages           []llm.ChatMessage               `json:"messages"`
	PrefixContent      string                          `json:"prefix_content"`
	StepsUsed          int                             `json:"steps_used"`
	MaxSteps           int                             `json:"max_steps"`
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
	ExecCtx          ExecutionContext
	SystemPrefix     string
	Messages         []llm.ChatMessage
	MaxSteps         int
	StartStep        int
	InitialContent   string
	PendingToolCalls []llm.ToolCall
	ToolTimeout      time.Duration
	RecallMeta       *protocol.RecallMetaDTO
	OnEvent          func(AgentEvent)
}

type TurnResult struct {
	Content         string
	Status          protocol.MessageStatus
	EmptyCanceled   bool
	MemoryEvents    []protocol.MemoryEventDTO
	TotalUsage      llm.TokenUsage
	TotalCost       int64
	Steps           int
	PendingApproval *PendingApproval
}

type TurnHandler func(ctx context.Context, req TurnRequest) (TurnResult, error)

// Middleware wraps TurnExecutor execution for cross-cutting concerns (metrics, V2 approval gates, etc.).
type Middleware func(next TurnHandler) TurnHandler

// TurnExecutor is a minimal stateless event-driven agent loop inspired by pi-agent-core.
type TurnExecutor struct {
	provider    llm.Provider
	registry    *ToolRegistry
	usageHook   UsageHook
	maxSteps    int
	toolTimeout time.Duration
	middlewares []Middleware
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

	emit := func(eventType protocol.SSEEventType, data any) {
		if req.OnEvent != nil {
			req.OnEvent(AgentEvent{
				Type:      eventType,
				Timestamp: time.Now().UTC(),
				Data:      data,
			})
		}
	}

	execCtx := req.ExecCtx
	execCtx.EmitProgress = func(evt AgentEvent) {
		if evt.Timestamp.IsZero() {
			evt.Timestamp = time.Now().UTC()
		}
		if req.OnEvent != nil {
			req.OnEvent(evt)
		}
	}

	if req.RecallMeta != nil {
		emit(protocol.SSEEventRecallMeta, req.RecallMeta)
	}

	var tools []llm.ToolDefinition
	if execCtx.Model.SupportsTools && e.registry != nil {
		tools = e.registry.Definitions(ctx, execCtx)
	}

	messages := append([]llm.ChatMessage(nil), req.Messages...)
	var (
		fullText     strings.Builder
		deltaSeq     int64
		memoryEvents []protocol.MemoryEventDTO
		totalUsage   llm.TokenUsage
		totalCost    int64
	)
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
			// Use background context so cancelled turns still settle consumed tokens into usage_ledger.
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

	// executeToolBatch runs a sequence of tool calls; if any call requires approval,
	// it stops immediately and returns a non-nil PendingApproval snapshot.
	executeToolBatch := func(stepNum int, calls []llm.ToolCall) (*PendingApproval, bool) {
		for idx, tc := range calls {
			if ctx.Err() != nil {
				return nil, true
			}
			insp := e.registry.Inspect(ctx, execCtx, tc)
			if insp.RequiresApproval {
				risk := insp.RiskLevel
				if risk == "" {
					risk = protocol.ToolApprovalRiskWrite
				}
				var remaining []llm.ToolCall
				if idx+1 < len(calls) {
					remaining = append([]llm.ToolCall(nil), calls[idx+1:]...)
				}
				return &PendingApproval{
					SourceKey:          insp.SourceKey,
					ServiceLabel:       insp.ServiceLabel,
					ToolCall:           tc,
					RemainingToolCalls: remaining,
					HumanTitle:         insp.HumanTitle,
					HumanFields:        insp.HumanFields,
					RiskLevel:          risk,
					SystemPrefix:       req.SystemPrefix,
					Messages:           append([]llm.ChatMessage(nil), messages...),
					PrefixContent:      fullText.String(),
					StepsUsed:          stepNum,
					MaxSteps:           maxSteps,
				}, false
			}

			var inputMap map[string]any
			_ = json.Unmarshal(tc.Arguments, &inputMap)
			emit(protocol.SSEEventToolStart, protocol.SSEToolStartPayload{
				CallID:        tc.ID,
				ToolName:      tc.Name,
				SourceKey:     insp.SourceKey,
				DisplayStatus: insp.DisplayStatus,
				Input:         inputMap,
			})

			start := time.Now()
			toolCtx, cancelTool := context.WithTimeout(ctx, toolTimeout)
			providerName, res, execErr := e.registry.Execute(toolCtx, execCtx, tc)
			cancelTool()
			durMs := time.Since(start).Milliseconds()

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

			for _, me := range res.MemoryEvents {
				memoryEvents = append(memoryEvents, me)
				emit(protocol.SSEEventMemoryEvent, me)
			}

			emit(protocol.SSEEventToolEnd, protocol.SSEToolEndPayload{
				CallID:     tc.ID,
				ToolName:   tc.Name,
				Succeeded:  !res.IsError && execErr == nil,
				Summary:    res.Summary,
				Output:     map[string]any{"provider": providerName, "content": res.Content},
				DurationMs: durMs,
			})

			messages = append(messages, llm.ChatMessage{
				Role: llm.RoleTool,
				ToolResult: &llm.ToolResult{
					CallID:  tc.ID,
					Name:    tc.Name,
					Content: res.Content,
					IsError: res.IsError,
				},
			})
		}
		return nil, false
	}

	stepsRun := startStep - 1

	// If resuming from a paused approval step that had trailing tool calls, drain them first.
	if len(req.PendingToolCalls) > 0 && e.registry != nil {
		pending, canceled := executeToolBatch(stepsRun, req.PendingToolCalls)
		if canceled {
			return buildStoppedResult(fullText.String(), memoryEvents, totalUsage, totalCost, stepsRun), nil
		}
		if pending != nil {
			return TurnResult{
				Content:         fullText.String(),
				Status:          protocol.MessageStatusAwaitingApproval,
				MemoryEvents:    memoryEvents,
				TotalUsage:      totalUsage,
				TotalCost:       totalCost,
				Steps:           stepsRun,
				PendingApproval: pending,
			}, nil
		}
	}

	for step := startStep; step <= maxSteps; step++ {
		if ctx.Err() != nil {
			return buildStoppedResult(fullText.String(), memoryEvents, totalUsage, totalCost, stepsRun), nil
		}
		stepsRun = step

		stream, err := e.provider.Stream(ctx, llm.StreamRequest{
			Model:        execCtx.Model,
			SystemPrefix: req.SystemPrefix,
			Tools:        tools,
			Messages:     messages,
			MaxTokens:    execCtx.Model.MaxOutputTokens,
		})
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return buildStoppedResult(fullText.String(), memoryEvents, totalUsage, totalCost, stepsRun), nil
			}
			emit(protocol.SSEEventError, protocol.SSEErrorPayload{
				Code:      protocol.ErrInternal,
				Message:   err.Error(),
				Retryable: true,
			})
			return TurnResult{
				Content:      fullText.String(),
				Status:       protocol.MessageStatusFailed,
				MemoryEvents: memoryEvents,
				TotalUsage:   totalUsage,
				TotalCost:    totalCost,
				Steps:        stepsRun,
			}, err
		}

		var (
			stepText  strings.Builder
			toolCalls []llm.ToolCall
			stepUsage llm.TokenUsage
			streamErr error
		)

		for chunk := range stream {
			if chunk.Err != nil {
				streamErr = chunk.Err
				break
			}
			if chunk.Delta != "" {
				stepText.WriteString(chunk.Delta)
				fullText.WriteString(chunk.Delta)
				deltaSeq++
				emit(protocol.SSEEventDelta, protocol.SSEDeltaPayload{
					Text: chunk.Delta,
					Seq:  deltaSeq,
				})
			}
			if chunk.ToolCall != nil {
				toolCalls = append(toolCalls, *chunk.ToolCall)
			}
			if chunk.Usage != nil {
				stepUsage = *chunk.Usage
			}
		}

		if ctx.Err() != nil {
			// Estimate partial input + output tokens if upstream did not emit final usage before cancellation.
			if stepUsage.IsZero() && stepText.Len() > 0 {
				stepUsage.InputTokens = estimateRequestInputTokens(req.SystemPrefix, messages)
				stepUsage.OutputTokens = int64(store.EstimateTokens(stepText.String()))
			}
			recordStepUsage(stepUsage)
			return buildStoppedResult(fullText.String(), memoryEvents, totalUsage, totalCost, stepsRun), nil
		}

		if streamErr != nil {
			recordStepUsage(stepUsage)
			emit(protocol.SSEEventError, protocol.SSEErrorPayload{
				Code:      protocol.ErrInternal,
				Message:   streamErr.Error(),
				Retryable: true,
			})
			return TurnResult{
				Content:      fullText.String(),
				Status:       protocol.MessageStatusFailed,
				MemoryEvents: memoryEvents,
				TotalUsage:   totalUsage,
				TotalCost:    totalCost,
				Steps:        stepsRun,
			}, streamErr
		}

		recordStepUsage(stepUsage)

		// Finish if no tool calls or step budget exhausted.
		if len(toolCalls) == 0 || step == maxSteps || e.registry == nil {
			break
		}

		messages = append(messages, llm.ChatMessage{
			Role:      llm.RoleAssistant,
			Content:   stepText.String(),
			ToolCalls: toolCalls,
		})

		pending, canceled := executeToolBatch(step, toolCalls)
		if canceled {
			return buildStoppedResult(fullText.String(), memoryEvents, totalUsage, totalCost, stepsRun), nil
		}
		if pending != nil {
			return TurnResult{
				Content:         fullText.String(),
				Status:          protocol.MessageStatusAwaitingApproval,
				MemoryEvents:    memoryEvents,
				TotalUsage:      totalUsage,
				TotalCost:       totalCost,
				Steps:           stepsRun,
				PendingApproval: pending,
			}, nil
		}
	}

	return TurnResult{
		Content:      fullText.String(),
		Status:       protocol.MessageStatusCompleted,
		MemoryEvents: memoryEvents,
		TotalUsage:   totalUsage,
		TotalCost:    totalCost,
		Steps:        stepsRun,
	}, nil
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
						total += 1200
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
		}
	}
	return total
}

func buildStoppedResult(content string, memEvts []protocol.MemoryEventDTO, totalUsage llm.TokenUsage, totalCost int64, steps int) TurnResult {
	return TurnResult{
		Content:       content,
		Status:        protocol.MessageStatusStopped,
		EmptyCanceled: strings.TrimSpace(content) == "",
		MemoryEvents:  memEvts,
		TotalUsage:    totalUsage,
		TotalCost:     totalCost,
		Steps:         steps,
	}
}
