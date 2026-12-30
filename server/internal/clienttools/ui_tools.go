package clienttools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	MaxChartLabels      = 50
	MaxChartSeries      = 6
	MaxQuestionItems    = 4
	MaxQuestionOptions  = 8
	MaxTodoItems        = 15
	MaxComparisonCols   = 4
	MaxComparisonDims   = 12
	MaxChecklistItems   = 20
	MinSummaryBullets   = 3
	MaxSummaryBullets   = 5
	MaxSummaryActions   = 2
	MaxSummaryTags      = 3
)

var validChartToneSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(protocol.ValidChartSemanticTones))
	for _, t := range protocol.ValidChartSemanticTones {
		m[t] = struct{}{}
	}
	return m
}()

// UIToolProvider implements the 4 zero-permission native UI tools (ask_user_question, todo_write,
// ui_chart, ui_widget). All 4 execute server-side with strict schema validation and zero WS RTT.
// V2.7: ask_user_question and todo_write are server-native built-in core tools (ToolSourceBuiltinServer),
// exposed whenever the turn is interactive (!IsScheduled && !Unattended) regardless of desktop online state.
// ui_chart and ui_widget are bound to persisted AllowClientTools (never transient ClientOnline).
type UIToolProvider struct{}

func NewUIToolProvider() *UIToolProvider {
	return &UIToolProvider{}
}

func (p *UIToolProvider) Name() string {
	return "builtin_client_ui"
}

func serverInteractiveUIAllowed(execCtx agent.ExecutionContext) bool {
	return !execCtx.IsScheduled && !execCtx.Unattended
}

func richClientUIAllowed(execCtx agent.ExecutionContext) bool {
	// V2.16: Rich UI tools are always exposed in interactive turns (!IsScheduled && !Unattended),
	// independent of transient live ClientCapabilities.UIRich or legacy AllowClientTools flags.
	return !execCtx.IsScheduled && !execCtx.Unattended
}

func (p *UIToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	descs := p.Descriptors(ctx, execCtx)
	out := make([]llm.ToolDefinition, 0, len(descs))
	for _, d := range descs {
		out = append(out, d.Definition)
	}
	return out
}

func (p *UIToolProvider) Descriptors(_ context.Context, execCtx agent.ExecutionContext) []agent.ToolDescriptor {
	if !serverInteractiveUIAllowed(execCtx) {
		return nil
	}
	var out []agent.ToolDescriptor

	// V2.7: ask_user_question and todo_write are server-native always-loaded core tools
	// independent of ClientOnline and AllowClientTools so the core tools[] prefix stays 100% stable.
	out = append(out, agent.ToolDescriptor{
		ID:           "ask_user_question",
		Source:       agent.ToolSourceBuiltinServer,
		SourceKey:    "builtin:ui",
		Target:       agent.ExecutionTargetServer,
		RiskLevel:    agent.RiskL0UI,
		AlwaysLoaded: true,
		DisplayLabel: "ask user question",
		RunningLabel: "等待确认偏好",
		ActionLabel:  "澄清提问",
		CapsuleMode:  agent.CapsuleModeHidden,
		DomainGroup:  "Interactive UI",
		SearchKeywords: []string{
			"ask", "question", "clarify", "questionnaire", "提问", "澄清", "选择", "选项",
		},
		Definition: llm.ToolDefinition{
			Name:        "ask_user_question",
			Description: "Present 1-4 structured single-select or multi-select question cards when multiple key decision branches require explicit user preferences (the UI automatically adds an 'Other' free-text option, so do not add one manually). Pauses the turn until the user responds.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"questions": map[string]any{
						"type":        "array",
						"minItems":    1,
						"maxItems":    MaxQuestionItems,
						"description": "1 to 4 structured questions for the user to confirm.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":           map[string]any{"type": "string", "description": "Unique question ID, e.g. q1."},
								"prompt":       map[string]any{"type": "string", "description": "Concise question prompt."},
								"multi_select": map[string]any{"type": "boolean", "description": "Whether multiple options may be selected (default false)."},
								"options": map[string]any{
									"type":     "array",
									"minItems": 1,
									"maxItems": MaxQuestionOptions,
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"id":          map[string]any{"type": "string"},
											"label":       map[string]any{"type": "string"},
											"description": map[string]any{"type": "string"},
											"recommended": map[string]any{"type": "boolean"},
										},
										"required": []string{"label"},
									},
								},
							},
							"required": []string{"prompt", "options"},
						},
					},
				},
				"required": []string{"questions"},
			},
		},
	})

	out = append(out, agent.ToolDescriptor{
		ID:           "todo_write",
		Source:       agent.ToolSourceBuiltinServer,
		SourceKey:    "builtin:ui",
		Target:       agent.ExecutionTargetServer,
		RiskLevel:    agent.RiskL0UI,
		AlwaysLoaded: true,
		DisplayLabel: "update task checklist",
		RunningLabel: "正在更新任务进度",
		ActionLabel:  "更新任务清单",
		CapsuleMode:  agent.CapsuleModeHidden,
		DomainGroup:  "Interactive UI",
		SearchKeywords: []string{
			"todo", "plan", "progress", "steps", "任务", "清单", "进度", "步骤",
		},
		Definition: llm.ToolDefinition{
			Name:        "todo_write",
			Description: "Maintain a compact live task checklist (1-15 items) during multi-step tasks (3+ steps). Pass the full updated list on each call.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"items": map[string]any{
						"type":     "array",
						"minItems": 1,
						"maxItems": MaxTodoItems,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":          map[string]any{"type": "string"},
								"title":       map[string]any{"type": "string"},
								"status":      map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}},
								"active_form": map[string]any{"type": "string"},
							},
							"required": []string{"title", "status"},
						},
					},
				},
				"required": []string{"items"},
			},
		},
	})

	if richClientUIAllowed(execCtx) {
		out = append(out,
			agent.ToolDescriptor{
				ID:           "ui_chart",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    "client:ui",
				Target:       agent.ExecutionTargetServer,
				RiskLevel:    agent.RiskL0UI,
				AlwaysLoaded: false,
				DisplayLabel: "render chart",
				RunningLabel: "正在绘制图表",
				ActionLabel:  "绘制原生图表",
				CapsuleMode:  agent.CapsuleModeHidden,
				DomainGroup:  "Charts & Rich Widgets",
				SearchKeywords: []string{
					"chart", "bar", "line", "pie", "donut", "graph", "plot", "图表", "柱状图", "折线图", "饼图", "环图", "趋势图", "可视化",
				},
				Definition: llm.ToolDefinition{
					Name:        "ui_chart",
					Description: "Render a native interactive data chart (bar, line, or pie with donut=true by default). Returns a server-verified block_id that can optionally be positioned inline via ```fairy-block <block_id>```.",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"chart_type":   map[string]any{"type": "string", "enum": []string{"bar", "line", "pie"}},
							"title":        map[string]any{"type": "string"},
							"subtitle":     map[string]any{"type": "string"},
							"unit":         map[string]any{"type": "string"},
							"labels":       map[string]any{"type": "array", "minItems": 1, "maxItems": MaxChartLabels, "items": map[string]any{"type": "string"}},
							"series": map[string]any{
								"type":     "array",
								"minItems": 1,
								"maxItems": MaxChartSeries,
								"items": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"name":          map[string]any{"type": "string"},
										"values":        map[string]any{"type": "array", "items": map[string]any{"type": "number"}},
										"semantic_tone": map[string]any{"type": "string", "enum": protocol.ValidChartSemanticTones},
									},
									"required": []string{"name", "values"},
								},
							},
							"donut":        map[string]any{"type": "boolean", "description": "For pie charts, defaults to true (donut style)."},
							"center_label": map[string]any{"type": "string"},
							"center_value": map[string]any{"type": "string"},
							"show_area":    map[string]any{"type": "boolean"},
							"stacked":      map[string]any{"type": "boolean"},
						},
						"required": []string{"chart_type", "title", "labels", "series"},
					},
				},
			},
			agent.ToolDescriptor{
				ID:           "ui_widget",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    "client:ui",
				Target:       agent.ExecutionTargetServer,
				RiskLevel:    agent.RiskL0UI,
				AlwaysLoaded: false,
				DisplayLabel: "render interactive widget",
				RunningLabel: "正在生成信息卡片",
				ActionLabel:  "生成富卡片",
				CapsuleMode:  agent.CapsuleModeHidden,
				DomainGroup:  "Charts & Rich Widgets",
				SearchKeywords: []string{
					"widget", "card", "metrics", "kpi", "comparison", "summary", "checklist", "卡片", "指标", "对比表", "摘要卡", "清单",
				},
				Definition: llm.ToolDefinition{
					Name:        "ui_widget",
					Description: "Render a safe declarative UI widget (metrics: 2-4 KPI cards; comparison: up to 4 option columns; summary_card: preset-icon summary card; checklist: interactive checklist). Returns a server-verified block_id.",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"widget_type":  map[string]any{"type": "string", "enum": []string{"metrics", "comparison", "summary_card", "checklist"}},
							"title":        map[string]any{"type": "string"},
							"metrics":      map[string]any{"type": "array", "description": "2-4 KPI metric items (required when widget_type=metrics)."},
							"comparison":   map[string]any{"type": "object", "description": "Option comparison matrix (required when widget_type=comparison, max 4 option columns)."},
							"summary_card": map[string]any{"type": "object", "description": "Summary card payload (required when widget_type=summary_card; icon_id must be from the 16 preset safe icons, 3-5 bullets, 0-2 actions)."},
							"checklist":    map[string]any{"type": "object", "description": "Interactive checklist payload (required when widget_type=checklist)."},
						},
						"required": []string{"widget_type"},
					},
				},
			},
		)
	}

	return out
}

func (p *UIToolProvider) Execute(_ context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if !serverInteractiveUIAllowed(execCtx) {
		return agent.ToolExecutionResult{
			Content: "Interactive UI tools are unavailable during scheduled or unattended turns.",
			IsError: true,
		}, nil
	}

	switch call.Name {
	case "ask_user_question":
		return executeAskUserQuestion(call.Arguments)
	case "todo_write":
		return executeTodoWrite(call.Arguments)
	case "ui_chart":
		if !richClientUIAllowed(execCtx) {
			return agent.ToolExecutionResult{
				Content: "Rich interactive chart widgets are not enabled for this assistant.",
				IsError: true,
			}, nil
		}
		if execCtx.ClientOnline && execCtx.ClientCapabilities != nil && !execCtx.ClientCapabilities.UIRich {
			return agent.ToolExecutionResult{
				Content: "The desktop client has disabled rich UI widgets (ui_rich). Present the data using plain text or a Markdown table instead.",
				IsError: true,
			}, nil
		}
		return executeUIChart(call.Arguments)
	case "ui_widget":
		if !richClientUIAllowed(execCtx) {
			return agent.ToolExecutionResult{
				Content: "Rich interactive card widgets are not enabled for this assistant.",
				IsError: true,
			}, nil
		}
		if execCtx.ClientOnline && execCtx.ClientCapabilities != nil && !execCtx.ClientCapabilities.UIRich {
			return agent.ToolExecutionResult{
				Content: "The desktop client has disabled rich UI widgets (ui_rich). Present the information using plain text or Markdown instead.",
				IsError: true,
			}, nil
		}
		return executeUIWidget(call.Arguments)
	default:
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("unknown ui tool %q", call.Name),
			IsError: true,
		}, fmt.Errorf("unknown ui tool %q", call.Name)
	}
}

func executeAskUserQuestion(raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var args struct {
		Questions []protocol.ToolQuestionItemDTO `json:"questions"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("ask_user_question invalid arguments: %v", err),
			IsError: true,
		}, nil
	}
	validated, err := ValidateQuestionItems(args.Questions)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("ask_user_question validation failed: %v", err),
			IsError: true,
		}, nil
	}
	return agent.ToolExecutionResult{
		Content:          `{"status":"awaiting_question"}`,
		PendingQuestions: validated,
		CapsuleMode:      agent.CapsuleModeHidden,
	}, nil
}

// ValidateQuestionItems enforces ask_user_question schema bounds (1-4 questions, 1-8 options).
func ValidateQuestionItems(in []protocol.ToolQuestionItemDTO) ([]protocol.ToolQuestionItemDTO, error) {
	if len(in) < 1 || len(in) > MaxQuestionItems {
		return nil, fmt.Errorf("questions must contain between 1 and %d items", MaxQuestionItems)
	}
	out := make([]protocol.ToolQuestionItemDTO, 0, len(in))
	seenQ := make(map[string]struct{}, len(in))
	for i, q := range in {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			id = fmt.Sprintf("q%d", i+1)
		}
		if utf8.RuneCountInString(id) > 64 {
			return nil, fmt.Errorf("question id too long")
		}
		if _, dup := seenQ[id]; dup {
			return nil, fmt.Errorf("duplicate question id %q", id)
		}
		seenQ[id] = struct{}{}

		prompt := strings.TrimSpace(q.Prompt)
		if prompt == "" || utf8.RuneCountInString(prompt) > 240 {
			return nil, fmt.Errorf("question %q prompt must be 1..240 chars", id)
		}
		if len(q.Options) < 1 || len(q.Options) > MaxQuestionOptions {
			return nil, fmt.Errorf("question %q options must contain between 1 and %d items", id, MaxQuestionOptions)
		}

		opts := make([]protocol.ToolQuestionOptionDTO, 0, len(q.Options))
		seenOpt := make(map[string]struct{}, len(q.Options))
		hasRecommended := false
		for j, o := range q.Options {
			oid := strings.TrimSpace(o.ID)
			if oid == "" {
				oid = fmt.Sprintf("opt%d", j+1)
			}
			if utf8.RuneCountInString(oid) > 64 {
				return nil, fmt.Errorf("option id too long")
			}
			if _, dup := seenOpt[oid]; dup {
				return nil, fmt.Errorf("duplicate option id %q in question %q", oid, id)
			}
			seenOpt[oid] = struct{}{}

			label := strings.TrimSpace(o.Label)
			if label == "" || utf8.RuneCountInString(label) > 80 {
				return nil, fmt.Errorf("option %q label must be 1..80 chars", oid)
			}
			desc := truncateRunes(strings.TrimSpace(o.Description), 160)
			rec := o.Recommended
			if !q.MultiSelect && rec {
				if hasRecommended {
					rec = false
				} else {
					hasRecommended = true
				}
			}
			opts = append(opts, protocol.ToolQuestionOptionDTO{
				ID:          oid,
				Label:       label,
				Description: desc,
				Recommended: rec,
			})
		}
		out = append(out, protocol.ToolQuestionItemDTO{
			ID:          id,
			Prompt:      prompt,
			MultiSelect: q.MultiSelect,
			Options:     opts,
		})
	}
	return out, nil
}

func executeTodoWrite(raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var args struct {
		Items []protocol.TodoItemDTO `json:"items"`
		Todos []protocol.TodoItemDTO `json:"todos"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("todo_write invalid arguments: %v", err),
			IsError: true,
		}, nil
	}
	items := args.Items
	if len(items) == 0 && len(args.Todos) > 0 {
		items = args.Todos
	}
	validated, err := ValidateTodoItems(items)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("todo_write validation failed: %v", err),
			IsError: true,
		}, nil
	}
	resp, _ := json.Marshal(map[string]any{
		"ok":    true,
		"count": len(validated),
	})
	return agent.ToolExecutionResult{
		Content:       string(resp),
		TodoItems:     validated,
		HasTodoUpdate: true,
		CapsuleMode:   agent.CapsuleModeHidden,
	}, nil
}

// ValidateTodoItems enforces todo_write bounds (1-15 items, valid status enum).
func ValidateTodoItems(in []protocol.TodoItemDTO) ([]protocol.TodoItemDTO, error) {
	if len(in) < 1 || len(in) > MaxTodoItems {
		return nil, fmt.Errorf("items must contain between 1 and %d todos", MaxTodoItems)
	}
	out := make([]protocol.TodoItemDTO, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for i, it := range in {
		id := strings.TrimSpace(it.ID)
		if id == "" {
			id = fmt.Sprintf("t%d", i+1)
		}
		if utf8.RuneCountInString(id) > 64 {
			return nil, fmt.Errorf("todo id too long")
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("duplicate todo id %q", id)
		}
		seen[id] = struct{}{}

		title := strings.TrimSpace(it.Title)
		if title == "" || utf8.RuneCountInString(title) > 120 {
			return nil, fmt.Errorf("todo %q title must be 1..120 chars", id)
		}
		switch it.Status {
		case protocol.TodoStatusPending, protocol.TodoStatusInProgress, protocol.TodoStatusCompleted:
		default:
			return nil, fmt.Errorf("todo %q has invalid status %q", id, it.Status)
		}
		out = append(out, protocol.TodoItemDTO{
			ID:         id,
			Title:      title,
			Status:     it.Status,
			ActiveForm: truncateRunes(strings.TrimSpace(it.ActiveForm), 120),
		})
	}
	return out, nil
}

func executeUIChart(raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var spec protocol.UIChartSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("ui_chart invalid arguments: %v", err),
			IsError: true,
		}, nil
	}
	validated, err := ValidateUIChartSpec(spec)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("ui_chart validation failed: %v", err),
			IsError: true,
		}, nil
	}
	// Block ID is strictly server-generated so prompt injection cannot forge or collide IDs.
	blockID := "blk_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	block := protocol.UIBlockDTO{
		BlockID:   blockID,
		Type:      protocol.UIBlockTypeChart,
		Title:     validated.Title,
		Chart:     &validated,
		CreatedAt: time.Now().UTC(),
	}
	resp, _ := json.Marshal(map[string]any{
		"ok":       true,
		"block_id": blockID,
		"hint":     fmt.Sprintf("Chart created and saved. To place it at a specific spot in your reply, output a standalone line ```fairy-block %s```; otherwise it renders automatically at the end.", blockID),
	})
	return agent.ToolExecutionResult{
		Content:     string(resp),
		UIBlocks:    []protocol.UIBlockDTO{block},
		CapsuleMode: agent.CapsuleModeHidden,
	}, nil
}

// ValidateUIChartSpec strictly validates a V5.1 native chart spec against type, palette, and DoS limits.
func ValidateUIChartSpec(in protocol.UIChartSpec) (protocol.UIChartSpec, error) {
	switch in.ChartType {
	case protocol.UIChartTypeBar, protocol.UIChartTypeLine, protocol.UIChartTypePie:
	default:
		return protocol.UIChartSpec{}, fmt.Errorf("chart_type must be bar, line, or pie")
	}
	title := strings.TrimSpace(in.Title)
	if title == "" || utf8.RuneCountInString(title) > 80 {
		return protocol.UIChartSpec{}, fmt.Errorf("title must be 1..80 chars")
	}
	if len(in.Labels) < 1 || len(in.Labels) > MaxChartLabels {
		return protocol.UIChartSpec{}, fmt.Errorf("labels must contain 1..%d items", MaxChartLabels)
	}
	labels := make([]string, len(in.Labels))
	for i, lbl := range in.Labels {
		trimmed := strings.TrimSpace(lbl)
		if trimmed == "" || utf8.RuneCountInString(trimmed) > 40 {
			return protocol.UIChartSpec{}, fmt.Errorf("label[%d] must be 1..40 chars", i)
		}
		labels[i] = trimmed
	}
	if len(in.Series) < 1 || len(in.Series) > MaxChartSeries {
		return protocol.UIChartSpec{}, fmt.Errorf("series must contain 1..%d items", MaxChartSeries)
	}
	if in.ChartType == protocol.UIChartTypePie && len(in.Series) != 1 {
		return protocol.UIChartSpec{}, fmt.Errorf("pie chart must contain exactly 1 series")
	}

	series := make([]protocol.UIChartSeries, len(in.Series))
	for i, s := range in.Series {
		name := strings.TrimSpace(s.Name)
		if name == "" || utf8.RuneCountInString(name) > 40 {
			return protocol.UIChartSpec{}, fmt.Errorf("series[%d].name must be 1..40 chars", i)
		}
		if len(s.Values) != len(labels) {
			return protocol.UIChartSpec{}, fmt.Errorf("series[%d].values length (%d) must match labels length (%d)", i, len(s.Values), len(labels))
		}
		var pieSum float64
		vals := make([]float64, len(s.Values))
		for j, v := range s.Values {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return protocol.UIChartSpec{}, fmt.Errorf("series[%d].values[%d] must be a finite number", i, j)
			}
			if in.ChartType == protocol.UIChartTypePie && v < 0 {
				return protocol.UIChartSpec{}, fmt.Errorf("pie chart values must be non-negative")
			}
			pieSum += v
			vals[j] = v
		}
		if in.ChartType == protocol.UIChartTypePie && pieSum <= 0 {
			return protocol.UIChartSpec{}, fmt.Errorf("pie chart must have at least one positive value")
		}
		tone := strings.ToLower(strings.TrimSpace(s.SemanticTone))
		if tone == "" {
			tone = protocol.ValidChartSemanticTones[i%len(protocol.ValidChartSemanticTones)]
		} else if _, ok := validChartToneSet[tone]; !ok {
			return protocol.UIChartSpec{}, fmt.Errorf("series[%d].semantic_tone %q is not in the 6-color semantic palette", i, s.SemanticTone)
		}
		series[i] = protocol.UIChartSeries{
			Name:         name,
			Values:       vals,
			SemanticTone: tone,
		}
	}

	out := protocol.UIChartSpec{
		ChartType:   in.ChartType,
		Title:       title,
		Subtitle:    truncateRunes(strings.TrimSpace(in.Subtitle), 120),
		Unit:        truncateRunes(strings.TrimSpace(in.Unit), 24),
		Labels:      labels,
		Series:      series,
		ShowArea:    in.ShowArea && in.ChartType == protocol.UIChartTypeLine,
		Stacked:     in.Stacked && in.ChartType == protocol.UIChartTypeBar,
		CenterLabel: truncateRunes(strings.TrimSpace(in.CenterLabel), 32),
		CenterValue: truncateRunes(strings.TrimSpace(in.CenterValue), 32),
	}
	if in.ChartType == protocol.UIChartTypePie {
		donut := true
		if in.Donut != nil {
			donut = *in.Donut
		}
		out.Donut = &donut
	}
	return out, nil
}

func executeUIWidget(raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var spec protocol.UIWidgetSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("ui_widget invalid arguments: %v", err),
			IsError: true,
		}, nil
	}
	validated, title, err := ValidateUIWidgetSpec(spec)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("ui_widget validation failed: %v", err),
			IsError: true,
		}, nil
	}
	blockID := "blk_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	block := protocol.UIBlockDTO{
		BlockID:   blockID,
		Type:      protocol.UIBlockTypeWidget,
		Title:     title,
		Widget:    &validated,
		CreatedAt: time.Now().UTC(),
	}
	resp, _ := json.Marshal(map[string]any{
		"ok":       true,
		"block_id": blockID,
		"hint":     fmt.Sprintf("Widget created and saved. To place it at a specific spot in your reply, output a standalone line ```fairy-block %s```; otherwise it renders automatically at the end.", blockID),
	})
	return agent.ToolExecutionResult{
		Content:     string(resp),
		UIBlocks:    []protocol.UIBlockDTO{block},
		CapsuleMode: agent.CapsuleModeHidden,
	}, nil
}

// ValidateUIWidgetSpec strictly validates the 4 controlled declarative widget types.
func ValidateUIWidgetSpec(in protocol.UIWidgetSpec) (protocol.UIWidgetSpec, string, error) {
	baseTitle := truncateRunes(strings.TrimSpace(in.Title), 80)

	switch in.WidgetType {
	case protocol.UIWidgetMetrics:
		if len(in.Metrics) < 2 || len(in.Metrics) > 4 {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("metrics widget requires 2..4 items")
		}
		items := make([]protocol.UIMetricItem, len(in.Metrics))
		for i, m := range in.Metrics {
			lbl := strings.TrimSpace(m.Label)
			val := strings.TrimSpace(m.Value)
			if lbl == "" || utf8.RuneCountInString(lbl) > 40 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("metrics[%d].label must be 1..40 chars", i)
			}
			if val == "" || utf8.RuneCountInString(val) > 40 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("metrics[%d].value must be 1..40 chars", i)
			}
			trend := strings.ToLower(strings.TrimSpace(m.Trend))
			switch trend {
			case "", "up", "down", "neutral":
			default:
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("metrics[%d].trend must be up, down, neutral, or empty", i)
			}
			items[i] = protocol.UIMetricItem{
				Label: lbl,
				Value: val,
				Delta: truncateRunes(strings.TrimSpace(m.Delta), 32),
				Trend: trend,
				Hint:  truncateRunes(strings.TrimSpace(m.Hint), 80),
			}
		}
		return protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetMetrics,
			Title:      baseTitle,
			Metrics:    items,
		}, baseTitle, nil

	case protocol.UIWidgetComparison:
		if in.Comparison == nil {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("comparison payload is required")
		}
		if len(in.Comparison.Dimensions) < 1 || len(in.Comparison.Dimensions) > MaxComparisonDims {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("comparison.dimensions must contain 1..%d items", MaxComparisonDims)
		}
		if len(in.Comparison.Options) < 2 || len(in.Comparison.Options) > MaxComparisonCols {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("comparison.options must contain 2..%d columns", MaxComparisonCols)
		}
		dims := make([]string, len(in.Comparison.Dimensions))
		for i, d := range in.Comparison.Dimensions {
			trimmed := strings.TrimSpace(d)
			if trimmed == "" || utf8.RuneCountInString(trimmed) > 40 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("comparison.dimensions[%d] must be 1..40 chars", i)
			}
			dims[i] = trimmed
		}
		opts := make([]protocol.UIComparisonOption, len(in.Comparison.Options))
		for i, o := range in.Comparison.Options {
			name := strings.TrimSpace(o.Name)
			if name == "" || utf8.RuneCountInString(name) > 40 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("comparison.options[%d].name must be 1..40 chars", i)
			}
			if len(o.Values) != len(dims) {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("comparison.options[%d].values length must match dimensions length", i)
			}
			vals := make([]string, len(o.Values))
			for j, v := range o.Values {
				vals[j] = truncateRunes(strings.TrimSpace(v), 120)
			}
			opts[i] = protocol.UIComparisonOption{
				Name:        name,
				Values:      vals,
				Recommended: o.Recommended,
				Badge:       truncateRunes(strings.TrimSpace(o.Badge), 24),
			}
		}
		return protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetComparison,
			Title:      baseTitle,
			Comparison: &protocol.UIComparisonData{
				Dimensions: dims,
				Options:    opts,
			},
		}, baseTitle, nil

	case protocol.UIWidgetSummaryCard:
		if in.SummaryCard == nil {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card payload is required")
		}
		sc := in.SummaryCard
		iconID := strings.ToLower(strings.TrimSpace(sc.IconID))
		if !protocol.IsValidSceneIcon(iconID) {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.icon_id %q is not in the 16 preset safe icon allowlist", sc.IconID)
		}
		cardTitle := strings.TrimSpace(sc.Title)
		if cardTitle == "" || utf8.RuneCountInString(cardTitle) > 80 {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.title must be 1..80 chars")
		}
		if len(sc.Tags) > MaxSummaryTags {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.tags max %d items", MaxSummaryTags)
		}
		tags := make([]string, 0, len(sc.Tags))
		for _, tg := range sc.Tags {
			if cleaned := truncateRunes(strings.TrimSpace(tg), 24); cleaned != "" {
				tags = append(tags, cleaned)
			}
		}
		if len(sc.Bullets) < MinSummaryBullets || len(sc.Bullets) > MaxSummaryBullets {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.bullets must contain %d..%d items", MinSummaryBullets, MaxSummaryBullets)
		}
		bullets := make([]string, len(sc.Bullets))
		for i, b := range sc.Bullets {
			trimmed := strings.TrimSpace(b)
			if trimmed == "" || utf8.RuneCountInString(trimmed) > 160 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.bullets[%d] must be 1..160 chars", i)
			}
			bullets[i] = trimmed
		}
		if len(sc.Actions) > MaxSummaryActions {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.actions max %d items", MaxSummaryActions)
		}
		actions := make([]protocol.UISummaryAction, 0, len(sc.Actions))
		for i, a := range sc.Actions {
			actType := strings.ToLower(strings.TrimSpace(a.Type))
			label := strings.TrimSpace(a.Label)
			payload := strings.TrimSpace(a.Payload)
			if label == "" || utf8.RuneCountInString(label) > 32 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.actions[%d].label must be 1..32 chars", i)
			}
			if payload == "" || utf8.RuneCountInString(payload) > 2048 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.actions[%d].payload must be 1..2048 chars", i)
			}
			switch actType {
			case "copy":
			case "open_url":
				if err := ValidateHTTPURL(payload); err != nil {
					return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.actions[%d].payload invalid URL: %w", i, err)
				}
			default:
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("summary_card.actions[%d].type must be copy or open_url", i)
			}
			actions = append(actions, protocol.UISummaryAction{
				Type:    actType,
				Label:   label,
				Payload: payload,
			})
		}
		if baseTitle == "" {
			baseTitle = cardTitle
		}
		return protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetSummaryCard,
			Title:      baseTitle,
			SummaryCard: &protocol.UISummaryCardData{
				IconID:   iconID,
				Title:    cardTitle,
				Subtitle: truncateRunes(strings.TrimSpace(sc.Subtitle), 120),
				Tags:     tags,
				Bullets:  bullets,
				Actions:  actions,
			},
		}, baseTitle, nil

	case protocol.UIWidgetChecklist:
		if in.Checklist == nil {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("checklist payload is required")
		}
		cl := in.Checklist
		clTitle := strings.TrimSpace(cl.Title)
		if clTitle == "" {
			clTitle = baseTitle
		}
		if clTitle == "" || utf8.RuneCountInString(clTitle) > 80 {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("checklist.title must be 1..80 chars")
		}
		if len(cl.Items) < 1 || len(cl.Items) > MaxChecklistItems {
			return protocol.UIWidgetSpec{}, "", fmt.Errorf("checklist.items must contain 1..%d items", MaxChecklistItems)
		}
		items := make([]protocol.UIChecklistItem, 0, len(cl.Items))
		seen := make(map[string]struct{}, len(cl.Items))
		for i, it := range cl.Items {
			id := strings.TrimSpace(it.ID)
			if id == "" {
				id = fmt.Sprintf("c%d", i+1)
			}
			if _, dup := seen[id]; dup {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("duplicate checklist item id %q", id)
			}
			seen[id] = struct{}{}
			text := strings.TrimSpace(it.Text)
			if text == "" || utf8.RuneCountInString(text) > 160 {
				return protocol.UIWidgetSpec{}, "", fmt.Errorf("checklist.items[%d].text must be 1..160 chars", i)
			}
			items = append(items, protocol.UIChecklistItem{
				ID:      id,
				Text:    text,
				Checked: it.Checked,
				Note:    truncateRunes(strings.TrimSpace(it.Note), 120),
			})
		}
		if baseTitle == "" {
			baseTitle = clTitle
		}
		return protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetChecklist,
			Title:      baseTitle,
			Checklist: &protocol.UIChecklistData{
				Title:         clTitle,
				Items:         items,
				AllowSyncBack: cl.AllowSyncBack,
			},
		}, baseTitle, nil

	default:
		return protocol.UIWidgetSpec{}, "", fmt.Errorf("widget_type must be metrics, comparison, summary_card, or checklist")
	}
}

// ValidateHTTPURL strictly allows only http:// and https:// URLs with a non-empty host
// and rejects userinfo spoofing (e.g. https://trusted.com@evil.com) and control characters.
func ValidateHTTPURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("url is required")
	}
	for _, r := range trimmed {
		if r < 32 || r == 127 {
			return fmt.Errorf("url contains control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("malformed url")
	}
	if u.User != nil {
		return fmt.Errorf("url userinfo is not allowed")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("protocol %q is not allowed (only http/https)", u.Scheme)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("url host is required")
	}
	return nil
}
