package clienttools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/filesecurity"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/shellrisk"
)

const (
	FileReadTimeout      = 30 * time.Second
	FileWriteTimeout     = 30 * time.Second
	DryRunDiffTimeout    = 20 * time.Second
	ShellDefaultTimeout  = 60
	ShellMaxTimeout      = 300
	ShellControlTimeout  = 15 * time.Second
	MaxFileWriteBytes    = 2 << 20 // 2 MiB
	MaxOutputPreviewRune = 2000
)

func v24cDescriptors(caps *protocol.ClientCapabilitiesDTO) []agent.ToolDescriptor {
	if caps == nil {
		return nil
	}
	var out []agent.ToolDescriptor

	// V2.7: Keep tool descriptions strictly static (never embed transient AuthorizedDirAliases)
	// so tools[] schemas stay byte-identical across disconnects and directory list updates.
	const aliasHint = ""

	if caps.FileRead && caps.AuthorizedDirCount > 0 {
		out = append(out,
			agent.ToolDescriptor{
				ID:           "file_glob",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    ClientToolSourceKey,
				Target:       agent.ExecutionTargetClient,
				RiskLevel:    agent.RiskL1Read,
				AlwaysLoaded: false,
				DisplayLabel: "查找本地文件",
				RunningLabel: "正在查找本地文件",
				ActionLabel:  "查找本地文件",
				CapsuleMode:  agent.CapsuleModeHidden,
				DomainGroup:  "本机文件",
				SearchKeywords: []string{
					"file", "glob", "find", "list", "dir", "directory", "folder", "文件", "目录", "查找文件", "列出文件",
				},
				Definition: llm.ToolDefinition{
					Name:        "file_glob",
					Description: "按通配符列出已授权目录内的本地文件" + aliasHint + "，自动跳过 .git / node_modules 等无关目录，最多返回 200 条按修改时间倒序的结果。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"pattern": map[string]any{
								"type":        "string",
								"description": "匹配模式（默认 \"**/*\"，例如 \"*.md\"、\"src/**/*.go\"）",
								"default":     "**/*",
							},
							"path": map[string]any{
								"type":        "string",
								"description": "可选限定目录（授权目录别名或子路径）",
							},
							"limit": map[string]any{
								"type":        "integer",
								"description": "最多返回文件数量（默认 200，上限 200）",
								"default":     200,
							},
						},
					},
				},
			},
			agent.ToolDescriptor{
				ID:           "file_grep",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    ClientToolSourceKey,
				Target:       agent.ExecutionTargetClient,
				RiskLevel:    agent.RiskL1Read,
				AlwaysLoaded: false,
				DisplayLabel: "搜索本地文件内容",
				RunningLabel: "正在搜索本地文件内容",
				ActionLabel:  "搜索本地文件",
				CapsuleMode:  agent.CapsuleModeHidden,
				DomainGroup:  "本机文件",
				SearchKeywords: []string{
					"file", "grep", "search", "regex", "text", "code", "搜索文件", "全文检索", "查找内容",
				},
				Definition: llm.ToolDefinition{
					Name:        "file_grep",
					Description: "在已授权目录内的文本文件中检索关键词或正则表达式" + aliasHint + "，自动跳过二进制与敏感密钥文件，最多返回 100 处命中及上下文。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"query": map[string]any{
								"type":        "string",
								"description": "要搜索的文本或 Go RE2 正则表达式",
							},
							"path": map[string]any{
								"type":        "string",
								"description": "可选限定搜索的子目录或文件",
							},
							"glob": map[string]any{
								"type":        "string",
								"description": "可选文件名过滤通配符（如 \"*.go\"、\"*.md\"）",
							},
							"is_regex": map[string]any{
								"type":        "boolean",
								"description": "是否按正则匹配（默认 false，字面量搜索）",
								"default":     false,
							},
							"case_sensitive": map[string]any{
								"type":        "boolean",
								"description": "是否区分大小写（默认 false）",
								"default":     false,
							},
							"limit": map[string]any{
								"type":        "integer",
								"description": "最多返回命中数（默认 100，上限 100）",
								"default":     100,
							},
						},
						"required": []string{"query"},
					},
				},
			},
			agent.ToolDescriptor{
				ID:           "file_read",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    ClientToolSourceKey,
				Target:       agent.ExecutionTargetClient,
				RiskLevel:    agent.RiskL1Read,
				AlwaysLoaded: false,
				DisplayLabel: "读取本地文件",
				RunningLabel: "正在读取本地文件",
				ActionLabel:  "读取本地文件",
				CapsuleMode:  agent.CapsuleModeHidden,
				DomainGroup:  "本机文件",
				SearchKeywords: []string{
					"file", "read", "cat", "view", "open", "pdf", "docx", "image", "读取文件", "查看文件", "本地文件",
				},
				Definition: llm.ToolDefinition{
					Name:        "file_read",
					Description: "读取已授权目录内的本地文件内容" + aliasHint + "，支持文本/代码分页读取、PDF/DOCX 文本提取，以及图片（当当前模型支持视觉时）。严禁读取密钥、证书、.env 等敏感文件。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path": map[string]any{
								"type":        "string",
								"description": "目标文件路径（授权目录别名/相对路径，或授权目录内路径）",
							},
							"offset": map[string]any{
								"type":        "integer",
								"description": "文本起始行号（1-based，默认 1）",
								"default":     1,
							},
							"limit": map[string]any{
								"type":        "integer",
								"description": "最多读取行数（默认 500，上限 2000）",
								"default":     500,
							},
							"page_start": map[string]any{
								"type":        "integer",
								"description": "PDF 起始页码（1-based，可选）",
							},
							"page_end": map[string]any{
								"type":        "integer",
								"description": "PDF 结束页码（1-based，可选）",
							},
						},
						"required": []string{"path"},
					},
				},
			},
		)
	}

	if caps.FileWrite && caps.AuthorizedDirCount > 0 {
		out = append(out,
			agent.ToolDescriptor{
				ID:             "file_write",
				Source:         agent.ToolSourceBuiltinClient,
				SourceKey:      ClientToolSourceKey,
				Target:         agent.ExecutionTargetClient,
				RiskLevel:      agent.RiskL2Write,
				AlwaysLoaded:   false,
				CompanionTools: []string{"file_read"},
				DisplayLabel:   "写入本地文件",
				RunningLabel:   "正在写入本地文件",
				ActionLabel:    "写入本地文件",
				CapsuleMode:    agent.CapsuleModeReceipt,
				DomainGroup:    "本机文件",
				SearchKeywords: []string{
					"file", "write", "create", "save", "overwrite", "写入文件", "新建文件", "保存文件",
				},
				Definition: llm.ToolDefinition{
					Name:        "file_write",
					Description: "在已授权目录内新建或完整覆写本地文件（上限 2 MiB，自动原子替换）" + aliasHint + "。分级授权模式下会先预检并生成 Diff 确认卡；敏感密钥文件不可写入。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path": map[string]any{
								"type":        "string",
								"description": "目标文件路径（位于已授权目录内）",
							},
							"content": map[string]any{
								"type":        "string",
								"description": "要写入的完整文本内容（上限 2 MiB）",
							},
							"expected_hash": map[string]any{
								"type":        "string",
								"description": "可选，原文件 SHA-256 哈希用于并发冲突校验",
							},
						},
						"required": []string{"path", "content"},
					},
				},
			},
			agent.ToolDescriptor{
				ID:             "file_edit",
				Source:         agent.ToolSourceBuiltinClient,
				SourceKey:      ClientToolSourceKey,
				Target:         agent.ExecutionTargetClient,
				RiskLevel:      agent.RiskL2Write,
				AlwaysLoaded:   false,
				CompanionTools: []string{"file_read"},
				DisplayLabel:   "编辑本地文件",
				RunningLabel:   "正在编辑本地文件",
				ActionLabel:    "编辑本地文件",
				CapsuleMode:    agent.CapsuleModeReceipt,
				DomainGroup:    "本机文件",
				SearchKeywords: []string{
					"file", "edit", "modify", "patch", "replace", "编辑文件", "修改文件", "替换内容",
				},
				Definition: llm.ToolDefinition{
					Name:        "file_edit",
					Description: "在已授权目录内对已有文本文件执行精确唯一片段替换（old_text 必须在文件中唯一命中一次）" + aliasHint + "。分级授权模式下会先执行 dry_run_diff 预检并生成 Diff 确认卡。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path": map[string]any{
								"type":        "string",
								"description": "目标文件路径（位于已授权目录内）",
							},
							"old_text": map[string]any{
								"type":        "string",
								"description": "原文件中待替换的精确唯一文本片段",
							},
							"new_text": map[string]any{
								"type":        "string",
								"description": "替换后的新文本内容",
							},
							"expected_hash": map[string]any{
								"type":        "string",
								"description": "可选，原文件 SHA-256 哈希用于并发冲突校验",
							},
						},
						"required": []string{"path", "old_text", "new_text"},
					},
				},
			},
		)
	}

	if caps.ShellExec && caps.AuthorizedDirCount > 0 {
		out = append(out,
			agent.ToolDescriptor{
				ID:             "shell_exec",
				Source:         agent.ToolSourceBuiltinClient,
				SourceKey:      ClientToolSourceKey,
				Target:         agent.ExecutionTargetClient,
				RiskLevel:      agent.RiskL3Exec,
				AlwaysLoaded:   false,
				CompanionTools: []string{"shell_output", "shell_kill"},
				DisplayLabel:   "执行本机命令",
				RunningLabel:   "正在执行本机命令",
				ActionLabel:    "执行本机命令",
				CapsuleMode:    agent.CapsuleModeReceipt,
				DomainGroup:    "本机命令执行",
				SearchKeywords: []string{
					"shell", "exec", "command", "bash", "zsh", "powershell", "cmd", "terminal", "run", "命令", "终端", "脚本", "执行命令",
				},
				Definition: llm.ToolDefinition{
					Name:        "shell_exec",
					Description: "在用户本机受控工作目录内执行 Shell/PowerShell 命令（默认 60s 超时，上限 300s；可选 background=true 后台运行并配合 shell_output/shell_kill 管控）。高危命令始终强制弹红标确认卡且不可口头批准。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"command": map[string]any{
								"type":        "string",
								"description": "要执行的完整命令行",
							},
							"cwd": map[string]any{
								"type":        "string",
								"description": "可选工作目录（必须位于已授权目录内；省略时默认首个授权目录）",
							},
							"timeout_seconds": map[string]any{
								"type":        "integer",
								"description": "前台超时秒数（默认 60，上限 300）",
								"default":     ShellDefaultTimeout,
							},
							"background": map[string]any{
								"type":        "boolean",
								"description": "是否以后台会话模式运行（默认 false）",
								"default":     false,
							},
							"shell": map[string]any{
								"type":        "string",
								"enum":        []string{"auto", "zsh", "bash", "sh", "powershell", "cmd"},
								"description": "可选指定解释器（默认 auto）",
							},
						},
						"required": []string{"command"},
					},
				},
			},
			agent.ToolDescriptor{
				ID:           "shell_output",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    ClientToolSourceKey,
				Target:       agent.ExecutionTargetClient,
				RiskLevel:    agent.RiskL1Read,
				AlwaysLoaded: false,
				DisplayLabel: "读取命令输出",
				RunningLabel: "正在查看命令输出",
				ActionLabel:  "查看命令输出",
				CapsuleMode:  agent.CapsuleModeHidden,
				DomainGroup:  "本机命令执行",
				SearchKeywords: []string{
					"shell", "output", "logs", "stdout", "session", "命令输出", "日志",
				},
				Definition: llm.ToolDefinition{
					Name:        "shell_output",
					Description: "增量读取后台运行中或刚结束的本机命令会话输出日志。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"session_id": map[string]any{
								"type":        "string",
								"description": "shell_exec 后台模式返回的 session_id",
							},
							"cursor": map[string]any{
								"type":        "integer",
								"description": "可选字节偏移游标（默认 0）",
								"default":     0,
							},
							"limit_bytes": map[string]any{
								"type":        "integer",
								"description": "单次最多读取字节数（默认 30000）",
								"default":     30000,
							},
						},
						"required": []string{"session_id"},
					},
				},
			},
			agent.ToolDescriptor{
				ID:           "shell_kill",
				Source:       agent.ToolSourceBuiltinClient,
				SourceKey:    ClientToolSourceKey,
				Target:       agent.ExecutionTargetClient,
				RiskLevel:    agent.RiskL2Write,
				AlwaysLoaded: false,
				DisplayLabel: "停止本机命令",
				RunningLabel: "正在停止本机命令",
				ActionLabel:  "停止本机命令",
				CapsuleMode:  agent.CapsuleModeReceipt,
				DomainGroup:  "本机命令执行",
				SearchKeywords: []string{
					"shell", "kill", "stop", "terminate", "cancel", "停止命令", "终止进程",
				},
				Definition: llm.ToolDefinition{
					Name:        "shell_kill",
					Description: "终止由 shell_exec 启动的后台本机命令会话及其整棵子进程树。",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"session_id": map[string]any{
								"type":        "string",
								"description": "要终止的后台命令 session_id",
							},
						},
						"required": []string{"session_id"},
					},
				},
			},
		)
	}

	return out
}

func (p *ClientToolProvider) inspectV24CTool(ctx context.Context, execCtx agent.ExecutionContext, caps *protocol.ClientCapabilitiesDTO, call llm.ToolCall) (agent.ToolCallInspection, bool) {
	allowAll := caps.PermissionMode.Normalize() == protocol.ClientPermissionAllowAll

	switch call.Name {
	case "file_glob":
		if !caps.FileRead || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在查找本地文件",
			RunningLabel:     "正在查找本地文件",
			ActionLabel:      "查找本地文件",
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true

	case "file_grep":
		if !caps.FileRead || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在搜索本地文件内容",
			RunningLabel:     "正在搜索本地文件内容",
			ActionLabel:      "搜索本地文件",
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true

	case "file_read":
		if !caps.FileRead || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在读取本地文件",
			RunningLabel:     "正在读取本地文件",
			ActionLabel:      "读取本地文件",
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true

	case "file_write", "file_edit":
		if !caps.FileWrite || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return p.inspectFileMutation(ctx, execCtx, caps, call, allowAll), true

	case "shell_exec":
		if !caps.ShellExec || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return p.inspectShellExec(execCtx, caps, call, allowAll), true

	case "shell_output":
		if !caps.ShellExec || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在查看命令输出",
			RunningLabel:     "正在查看命令输出",
			ActionLabel:      "查看命令输出",
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true

	case "shell_kill":
		if !caps.ShellExec || caps.AuthorizedDirCount <= 0 {
			return agent.ToolCallInspection{}, false
		}
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    "正在停止本机命令",
			RunningLabel:     "正在停止本机命令",
			ActionLabel:      "停止本机命令",
			CapsuleMode:      agent.CapsuleModeReceipt,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true
	}
	return agent.ToolCallInspection{}, false
}

type fileWriteArgs struct {
	Path         string `json:"path"`
	Content      string `json:"content"`
	ExpectedHash string `json:"expected_hash,omitempty"`
}

type fileEditArgs struct {
	Path         string `json:"path"`
	OldText      string `json:"old_text"`
	NewText      string `json:"new_text"`
	ExpectedHash string `json:"expected_hash,omitempty"`
}

type shellExecArgs struct {
	Command        string `json:"command"`
	CWD            string `json:"cwd,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Background     bool   `json:"background,omitempty"`
	Shell          string `json:"shell,omitempty"`
}

func validateFilePathServerSide(rawPath string, allowEmpty bool) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("path is required")
	}
	if bad, reason := filesecurity.IsUnsafeRawPath(trimmed); bad {
		return fmt.Errorf("路径无效：%s", reason)
	}
	if filesecurity.HasRelativeParentEscape(trimmed) {
		return fmt.Errorf("路径不能越出授权目录（禁止使用 .. 越级访问）")
	}
	if blocked, _ := filesecurity.CheckSensitivePath(trimmed); blocked {
		return fmt.Errorf("%s", filesecurity.SensitiveBlockUserMessage)
	}
	return nil
}

func parseAndValidateFileWriteArgs(raw json.RawMessage) (fileWriteArgs, json.RawMessage, error) {
	var args fileWriteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return fileWriteArgs{}, nil, fmt.Errorf("file_write 参数 JSON 无效：%w", err)
	}
	args.Path = strings.TrimSpace(args.Path)
	if err := validateFilePathServerSide(args.Path, false); err != nil {
		return fileWriteArgs{}, nil, err
	}
	if len(args.Content) > MaxFileWriteBytes {
		return fileWriteArgs{}, nil, fmt.Errorf("文件内容超过单次写入上限（最大 2 MiB）")
	}
	norm, _ := json.Marshal(args)
	return args, norm, nil
}

func parseAndValidateFileEditArgs(raw json.RawMessage) (fileEditArgs, json.RawMessage, error) {
	var args fileEditArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return fileEditArgs{}, nil, fmt.Errorf("file_edit 参数 JSON 无效：%w", err)
	}
	args.Path = strings.TrimSpace(args.Path)
	if err := validateFilePathServerSide(args.Path, false); err != nil {
		return fileEditArgs{}, nil, err
	}
	if args.OldText == "" {
		return fileEditArgs{}, nil, fmt.Errorf("old_text 不能为空，请提供文件中待替换的精确文本片段")
	}
	if args.OldText == args.NewText {
		return fileEditArgs{}, nil, fmt.Errorf("old_text 与 new_text 完全一致，无需修改")
	}
	if len(args.NewText) > MaxFileWriteBytes {
		return fileEditArgs{}, nil, fmt.Errorf("替换内容超过单次写入上限（最大 2 MiB）")
	}
	norm, _ := json.Marshal(args)
	return args, norm, nil
}

func parseAndValidateShellExecArgs(raw json.RawMessage) (shellExecArgs, json.RawMessage, error) {
	var args shellExecArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return shellExecArgs{}, nil, fmt.Errorf("shell_exec 参数 JSON 无效：%w", err)
	}
	args.Command = strings.TrimSpace(args.Command)
	if args.Command == "" {
		return shellExecArgs{}, nil, fmt.Errorf("command 不能为空")
	}
	args.CWD = strings.TrimSpace(args.CWD)
	if args.CWD != "" {
		if err := validateFilePathServerSide(args.CWD, false); err != nil {
			return shellExecArgs{}, nil, fmt.Errorf("cwd 校验失败：%w", err)
		}
	}
	if args.TimeoutSeconds <= 0 {
		args.TimeoutSeconds = ShellDefaultTimeout
	}
	if args.TimeoutSeconds > ShellMaxTimeout {
		args.TimeoutSeconds = ShellMaxTimeout
	}
	args.Shell = strings.ToLower(strings.TrimSpace(args.Shell))
	if args.Shell != "" {
		switch args.Shell {
		case "auto", "zsh", "bash", "sh", "powershell", "cmd":
		default:
			return shellExecArgs{}, nil, fmt.Errorf("不支持的 shell 类型 %q", args.Shell)
		}
	}
	norm, _ := json.Marshal(args)
	return args, norm, nil
}

func (p *ClientToolProvider) inspectFileMutation(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	caps *protocol.ClientCapabilitiesDTO,
	call llm.ToolCall,
	allowAll bool,
) agent.ToolCallInspection {
	actionLabel := "写入本地文件"
	runningLabel := "正在写入本地文件"
	if call.Name == "file_edit" {
		actionLabel = "编辑本地文件"
		runningLabel = "正在编辑本地文件"
	}

	var (
		targetPath string
		normArgs   json.RawMessage
		valErr     error
	)
	if call.Name == "file_write" {
		var a fileWriteArgs
		a, normArgs, valErr = parseAndValidateFileWriteArgs(call.Arguments)
		targetPath = a.Path
	} else {
		var a fileEditArgs
		a, normArgs, valErr = parseAndValidateFileEditArgs(call.Arguments)
		targetPath = a.Path
	}
	if valErr != nil {
		errPayload, _ := json.Marshal(map[string]any{
			"ok":              false,
			"precheck_failed": true,
			"error_code":      "validation_error",
			"error":           valErr.Error(),
		})
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			RunningLabel:     runningLabel,
			ActionLabel:      actionLabel,
			CapsuleMode:      agent.CapsuleModeReceipt,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			PrecheckError:    string(errPayload),
		}
	}

	// PM-6: If this L2_WRITE tool was remembered for the current single Run chain,
	// or if client is in allow_all mode, skip confirmation card and run directly in Execute.
	l2Remembered := !allowAll &&
		!execCtx.IsScheduled && !execCtx.Unattended &&
		execCtx.AllowedTurnToolID != "" && execCtx.AllowedTurnToolID == call.Name
	if allowAll || l2Remembered {
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			DisplayStatus:    runningLabel,
			RunningLabel:     runningLabel,
			ActionLabel:      actionLabel,
			CapsuleMode:      agent.CapsuleModeReceipt,
			RequiresApproval: false,
			RiskLevel:        protocol.ToolApprovalRiskWrite,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}
	}

	// Tiered mode: MANDATORY read-only dry_run_diff precheck via WS before creating any confirmation card!
	if err := p.verifyBotAllowsClientTools(ctx, execCtx.UserID, execCtx.BotID); err != nil {
		errPayload, _ := json.Marshal(map[string]any{
			"ok":              false,
			"precheck_failed": true,
			"error_code":      "bot_client_tools_disabled",
			"error":           err.Error(),
		})
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			PrecheckError:    string(errPayload),
		}
	}
	if p.hub == nil {
		errPayload, _ := json.Marshal(map[string]any{
			"ok":              false,
			"precheck_failed": true,
			"error_code":      "client_hub_unavailable",
			"error":           "客户端通道未初始化，无法执行文件变更预检。",
		})
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			PrecheckError:    string(errPayload),
		}
	}

	precheckCallID := "dry_" + uuid.NewString()
	preCtx, cancel := context.WithTimeout(ctx, DryRunDiffTimeout)
	res, err := p.hub.InvokeTool(preCtx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:         precheckCallID,
		BotID:          execCtx.BotID,
		RunID:          execCtx.RunID,
		ToolName:       call.Name,
		Mode:           protocol.WSToolInvokeModeDryRunDiff,
		Arguments:      normArgs,
		TimeoutMs:      int(DryRunDiffTimeout.Milliseconds()),
		PermissionMode: caps.PermissionMode.Normalize(),
	}, DryRunDiffTimeout, nil)
	cancel()

	if err != nil {
		errPayload, _ := json.Marshal(map[string]any{
			"ok":              false,
			"precheck_failed": true,
			"error_code":      "dry_run_transport_error",
			"error":           formatClientInvokeError(err),
		})
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			PrecheckError:    string(errPayload),
		}
	}
	if !res.OK {
		errCode := firstNonEmpty(res.ErrorCode, "dry_run_diff_failed")
		errMsg := firstNonEmpty(res.ErrorMessage, "文件变更预检未通过，未生成确认卡片。")
		if call.Name == "file_edit" && !strings.Contains(errMsg, "file_read") {
			errMsg += " 请先调用 file_read 确认目标文件最新内容与精确上下文后再重试。"
		}
		errPayload, _ := json.Marshal(map[string]any{
			"ok":              false,
			"precheck_failed": true,
			"error_code":      errCode,
			"error":           errMsg,
		})
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			PrecheckError:    string(errPayload),
		}
	}

	opKind := normalizeOperationKind(res.OperationKind, call.Name, res.UIMeta)
	relPath := firstNonEmpty(res.TargetRelPath, stringFromMap(res.UIMeta, "target_rel_path"), targetPath)
	revealPath := firstNonEmpty(res.RevealPath, stringFromMap(res.UIMeta, "reveal_path"), relPath)
	diffPreview := firstNonEmpty(res.DiffPreview, stringFromMap(res.UIMeta, "diff_preview"))
	linesAdded := res.LinesAdded
	if linesAdded == 0 {
		linesAdded = intFromMap(res.UIMeta, "lines_added")
	}
	linesRemoved := res.LinesRemoved
	if linesRemoved == 0 {
		linesRemoved = intFromMap(res.UIMeta, "lines_removed")
	}
	diffTotalLines := res.DiffTotalLines
	if diffTotalLines == 0 {
		diffTotalLines = intFromMap(res.UIMeta, "diff_total_lines")
	}
	if diffTotalLines == 0 && diffPreview != "" {
		diffTotalLines = strings.Count(strings.TrimRight(diffPreview, "\n"), "\n") + 1
	}
	expectedHash := firstNonEmpty(res.ExpectedHash, stringFromMap(res.UIMeta, "expected_hash"))

	uiMeta := make(map[string]any, len(res.UIMeta)+8)
	for k, v := range res.UIMeta {
		uiMeta[k] = v
	}
	uiMeta["operation_kind"] = opKind
	uiMeta["target_rel_path"] = relPath
	uiMeta["lines_added"] = linesAdded
	uiMeta["lines_removed"] = linesRemoved
	uiMeta["diff_total_lines"] = diffTotalLines
	uiMeta["diff_preview"] = diffPreview
	if revealPath != "" {
		uiMeta["reveal_path"] = revealPath
	}
	if expectedHash != "" {
		uiMeta["expected_hash"] = expectedHash
	}

	humanTitle := "修改本地文件"
	switch opKind {
	case "create":
		humanTitle = "新建本地文件"
	case "overwrite":
		humanTitle = "覆写本地文件"
	case "edit":
		humanTitle = "编辑本地文件"
	}
	changeSummary := fmt.Sprintf("+%d / -%d 行", linesAdded, linesRemoved)
	humanFields := []protocol.ToolApprovalFieldDTO{
		{Label: "目标文件", Value: relPath},
		{Label: "操作类型", Value: humanTitle},
		{Label: "变更统计", Value: changeSummary},
	}

	return agent.ToolCallInspection{
		Found:            true,
		SourceKey:        ClientToolSourceKey,
		ServiceLabel:     ClientToolServiceLabel,
		DisplayStatus:    runningLabel,
		RunningLabel:     runningLabel,
		ActionLabel:      actionLabel,
		CapsuleMode:      agent.CapsuleModeReceipt,
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		ExecutionTarget:  string(agent.ExecutionTargetClient),
		ClientInstanceID: execCtx.ClientInstanceID,
		HumanTitle:       humanTitle,
		HumanFields:      humanFields,
		DiffPreview:      diffPreview,
		RevealPath:       revealPath,
		UIMeta:           uiMeta,
	}
}

func (p *ClientToolProvider) inspectShellExec(
	execCtx agent.ExecutionContext,
	caps *protocol.ClientCapabilitiesDTO,
	call llm.ToolCall,
	allowAll bool,
) agent.ToolCallInspection {
	args, _, err := parseAndValidateShellExecArgs(call.Arguments)
	if err != nil {
		errPayload, _ := json.Marshal(map[string]any{
			"ok":              false,
			"precheck_failed": true,
			"error_code":      "validation_error",
			"error":           err.Error(),
		})
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        ClientToolSourceKey,
			ServiceLabel:     ClientToolServiceLabel,
			RunningLabel:     "正在执行本机命令",
			ActionLabel:      "执行本机命令",
			CapsuleMode:      agent.CapsuleModeReceipt,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			PrecheckError:    string(errPayload),
		}
	}

	analysis := shellrisk.Analyze(args.Command)

	// Hard Red Line #3: Even in allow_all mode, when confirm_high_risk_shell is true (default),
	// high_risk commands MUST still force a red physical confirmation card!
	requiresApproval := !allowAll || (analysis.Tier == shellrisk.TierHighRisk && caps.ConfirmHighRiskShell)

	humanTitle := "执行本机命令"
	switch analysis.Tier {
	case shellrisk.TierRead:
		humanTitle = "执行只读本机命令"
	case shellrisk.TierWrite:
		humanTitle = "执行本机命令（可能修改文件）"
	case shellrisk.TierHighRisk:
		humanTitle = "执行高危本机命令"
	}

	// Zero truncation on command in both HumanFields and ui_meta!
	humanFields := []protocol.ToolApprovalFieldDTO{
		{Label: "风险级别", Value: analysis.Label},
		{Label: "执行命令", Value: args.Command, Expandable: true},
	}
	if args.CWD != "" {
		humanFields = append(humanFields, protocol.ToolApprovalFieldDTO{Label: "工作目录", Value: args.CWD})
	}

	uiMeta := map[string]any{
		"shell_risk_tier": string(analysis.Tier),
		"risk_label":      analysis.Label,
		"command":         args.Command,
		"cwd":             args.CWD,
		"timeout_seconds": args.TimeoutSeconds,
		"background":      args.Background,
	}
	if args.Shell != "" {
		uiMeta["shell"] = args.Shell
	}
	if len(analysis.Reasons) > 0 {
		uiMeta["risk_reasons"] = analysis.Reasons
	}

	return agent.ToolCallInspection{
		Found:            true,
		SourceKey:        ClientToolSourceKey,
		ServiceLabel:     ClientToolServiceLabel,
		DisplayStatus:    "正在执行本机命令",
		RunningLabel:     "正在执行本机命令",
		ActionLabel:      "执行本机命令",
		CapsuleMode:      agent.CapsuleModeReceipt,
		RequiresApproval: requiresApproval,
		// Hard Red Line #2: L3_EXEC always maps to ToolApprovalRiskDestructive so
		// AllowRememberForTurn is ALWAYS false and remember_for_turn_scope is ALWAYS rejected.
		RiskLevel:        protocol.ToolApprovalRiskDestructive,
		ExecutionTarget:  string(agent.ExecutionTargetClient),
		ClientInstanceID: execCtx.ClientInstanceID,
		HumanTitle:       humanTitle,
		HumanFields:      humanFields,
		UIMeta:           uiMeta,
	}
}

func (p *ClientToolProvider) executeV24CTool(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	caps *protocol.ClientCapabilitiesDTO,
	rememberedApprovalID string,
	call llm.ToolCall,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error, bool) {
	switch call.Name {
	case "file_glob":
		if !caps.FileRead || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未启用本地文件只读权限或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execFileGlob(ctx, execCtx, call)
		return res, err, true

	case "file_grep":
		if !caps.FileRead || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未启用本地文件只读权限或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execFileGrep(ctx, execCtx, call)
		return res, err, true

	case "file_read":
		if !caps.FileRead || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未启用本地文件只读权限或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execFileRead(ctx, execCtx, call)
		return res, err, true

	case "file_write":
		if !caps.FileWrite || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未启用本地文件写入权限或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execFileWriteOrEdit(ctx, execCtx.UserID, execCtx.BotID, execCtx.RunID, execCtx.ClientInstanceID, rememberedApprovalID, "", call.ID, "file_write", call.Arguments, "", caps.PermissionMode, onProgress)
		return res, err, true

	case "file_edit":
		if !caps.FileWrite || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未启用本地文件编辑权限或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execFileWriteOrEdit(ctx, execCtx.UserID, execCtx.BotID, execCtx.RunID, execCtx.ClientInstanceID, rememberedApprovalID, "", call.ID, "file_edit", call.Arguments, "", caps.PermissionMode, onProgress)
		return res, err, true

	case "shell_exec":
		if !caps.ShellExec || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未开启「允许执行本机命令」能力或未配置授权目录，已拦截本次命令执行。", IsError: true}, nil, true
		}
		// Hard Red Lines #2 & #3 (server-side defense-in-depth):
		// Direct unapproved execution is strictly forbidden in tiered mode and for high-risk commands when ConfirmHighRiskShell=true.
		if caps.PermissionMode.Normalize() != protocol.ClientPermissionAllowAll {
			return agent.ToolExecutionResult{Content: "当前处于分层权限模式，本机命令须经用户确认后方可执行。", IsError: true}, nil, true
		}
		if parsedArgs, _, pErr := parseAndValidateShellExecArgs(call.Arguments); pErr == nil {
			if shellrisk.Analyze(parsedArgs.Command).Tier == shellrisk.TierHighRisk && caps.ConfirmHighRiskShell {
				return agent.ToolExecutionResult{Content: "高危命令受安全防线保护，必须经过用户点击确认卡上的『确认执行』后方可执行。", IsError: true}, nil, true
			}
		}
		res, err := p.execShellExec(ctx, execCtx.UserID, execCtx.BotID, execCtx.RunID, execCtx.ClientInstanceID, "", "", call.ID, call.Arguments, caps.PermissionMode, onProgress)
		return res, err, true

	case "shell_output":
		if !caps.ShellExec || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未开启「允许执行本机命令」能力或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execShellOutput(ctx, execCtx, call)
		return res, err, true

	case "shell_kill":
		if !caps.ShellExec || caps.AuthorizedDirCount <= 0 {
			return agent.ToolExecutionResult{Content: "客户端未开启「允许执行本机命令」能力或未配置授权目录。", IsError: true}, nil, true
		}
		res, err := p.execShellKill(ctx, execCtx, call)
		return res, err, true
	}
	return agent.ToolExecutionResult{}, nil, false
}

func (p *ClientToolProvider) executeApprovedV24CTool(
	ctx context.Context,
	approval store.ToolApproval,
	runID, instanceID, callID string,
	rawArgs json.RawMessage,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error, bool) {
	switch approval.ToolName {
	case "file_write", "file_edit":
		expectedHash := stringFromMap(approval.UIMeta, "expected_hash")
		res, err := p.execFileWriteOrEdit(ctx, approval.UserID, approval.BotID, runID, instanceID, approval.ID, approval.OperationID, callID, approval.ToolName, rawArgs, expectedHash, protocol.ClientPermissionTiered, onProgress)
		return res, err, true
	case "shell_exec":
		res, err := p.execShellExec(ctx, approval.UserID, approval.BotID, runID, instanceID, approval.ID, approval.OperationID, callID, rawArgs, protocol.ClientPermissionTiered, onProgress)
		return res, err, true
	}
	return agent.ToolExecutionResult{}, nil, false
}

func (p *ClientToolProvider) execFileGlob(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path,omitempty"`
		Limit   int    `json:"limit,omitempty"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return agent.ToolExecutionResult{Content: fmt.Sprintf("file_glob 参数无效：%v", err), IsError: true}, nil
		}
	}
	if err := validateFilePathServerSide(args.Path, true); err != nil {
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, nil
	}
	if strings.TrimSpace(args.Pattern) == "" {
		args.Pattern = "**/*"
	}
	if args.Limit <= 0 || args.Limit > 200 {
		args.Limit = 200
	}
	normArgs, _ := json.Marshal(args)

	wsCallID := firstNonEmpty(call.ID, "fglob_"+uuid.NewString())
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "file_glob",
		Arguments: normArgs,
		TimeoutMs: int(FileReadTimeout.Milliseconds()),
	}, FileReadTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{Content: formatClientInvokeError(err), Summary: "查找文件失败", IsError: true}, nil
	}
	if !res.OK {
		return agent.ToolExecutionResult{Content: firstNonEmpty(res.ErrorMessage, "查找本地文件失败"), IsError: true}, nil
	}
	return agent.ToolExecutionResult{
		Content:     firstNonEmpty(res.Content, "(未匹配到文件)"),
		Summary:     firstNonEmpty(res.Summary, "已查找本地文件"),
		CapsuleMode: agent.CapsuleModeHidden,
		DurationMs:  res.DurationMs,
	}, nil
}

func (p *ClientToolProvider) execFileGrep(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	var args struct {
		Query         string `json:"query"`
		Path          string `json:"path,omitempty"`
		Glob          string `json:"glob,omitempty"`
		IsRegex       bool   `json:"is_regex,omitempty"`
		CaseSensitive bool   `json:"case_sensitive,omitempty"`
		Limit         int    `json:"limit,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{Content: fmt.Sprintf("file_grep 参数无效：%v", err), IsError: true}, nil
	}
	if strings.TrimSpace(args.Query) == "" {
		return agent.ToolExecutionResult{Content: "file_grep 缺少必填参数 query", IsError: true}, nil
	}
	if err := validateFilePathServerSide(args.Path, true); err != nil {
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, nil
	}
	if args.Limit <= 0 || args.Limit > 100 {
		args.Limit = 100
	}
	normArgs, _ := json.Marshal(args)

	wsCallID := firstNonEmpty(call.ID, "fgrep_"+uuid.NewString())
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "file_grep",
		Arguments: normArgs,
		TimeoutMs: int(FileReadTimeout.Milliseconds()),
	}, FileReadTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{Content: formatClientInvokeError(err), Summary: "搜索文件失败", IsError: true}, nil
	}
	if !res.OK {
		return agent.ToolExecutionResult{Content: firstNonEmpty(res.ErrorMessage, "搜索本地文件失败"), IsError: true}, nil
	}
	return agent.ToolExecutionResult{
		Content:     firstNonEmpty(res.Content, "(未检索到匹配项)"),
		Summary:     firstNonEmpty(res.Summary, "已搜索本地文件"),
		CapsuleMode: agent.CapsuleModeHidden,
		DurationMs:  res.DurationMs,
	}, nil
}

func (p *ClientToolProvider) execFileRead(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	var args struct {
		Path      string `json:"path"`
		Offset    int    `json:"offset,omitempty"`
		Limit     int    `json:"limit,omitempty"`
		PageStart int    `json:"page_start,omitempty"`
		PageEnd   int    `json:"page_end,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{Content: fmt.Sprintf("file_read 参数无效：%v", err), IsError: true}, nil
	}
	args.Path = strings.TrimSpace(args.Path)
	if err := validateFilePathServerSide(args.Path, false); err != nil {
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, nil
	}
	if args.Offset <= 0 {
		args.Offset = 1
	}
	if args.Limit <= 0 {
		args.Limit = 500
	}
	if args.Limit > 2000 {
		args.Limit = 2000
	}
	normArgs, _ := json.Marshal(args)

	wsCallID := firstNonEmpty(call.ID, "fread_"+uuid.NewString())
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "file_read",
		Arguments: normArgs,
		TimeoutMs: int(FileReadTimeout.Milliseconds()),
	}, FileReadTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{Content: formatClientInvokeError(err), Summary: "读取文件失败", IsError: true}, nil
	}
	if !res.OK {
		return agent.ToolExecutionResult{Content: firstNonEmpty(res.ErrorMessage, "读取本地文件失败"), IsError: true}, nil
	}

	// Multimodal tool-image pipeline reuse (V2.4-B): if desktop returns an image file,
	// verify vision support and attach ContentPartImage for the current turn.
	if strings.TrimSpace(res.ImageBase64) != "" {
		if !execCtx.Model.SupportsVision {
			return agent.ToolExecutionResult{
				Content:     "目标文件为图片，但当前对话模型不支持视觉识别（supports_vision=false），无法直接查看图片内容。",
				Summary:     "图片文件（当前模型不支持看图）",
				IsError:     false,
				CapsuleMode: agent.CapsuleModeHidden,
			}, nil
		}
		imgBytes, mimeType, decErr := decodeClientImage(res.ImageBase64, res.MediaType)
		if decErr != nil {
			return agent.ToolExecutionResult{
				Content: fmt.Sprintf("本地图片文件解析失败：%v", decErr),
				IsError: true,
			}, nil
		}
		meta, _ := json.Marshal(map[string]any{
			"ok":         true,
			"kind":       "image",
			"path":       firstNonEmpty(res.TargetRelPath, args.Path),
			"media_type": mimeType,
			"bytes":      len(imgBytes),
		})
		return agent.ToolExecutionResult{
			Content: string(meta),
			Summary: firstNonEmpty(res.Summary, "已读取本地图片"),
			Images: []llm.ContentPart{{
				Type:     llm.ContentPartImage,
				MIMEType: mimeType,
				Data:     imgBytes,
			}},
			CapsuleMode: agent.CapsuleModeHidden,
			DurationMs:  res.DurationMs,
		}, nil
	}

	return agent.ToolExecutionResult{
		Content:     firstNonEmpty(res.Content, "(文件为空)"),
		Summary:     firstNonEmpty(res.Summary, "已读取本地文件"),
		CapsuleMode: agent.CapsuleModeHidden,
		DurationMs:  res.DurationMs,
	}, nil
}

func (p *ClientToolProvider) execFileWriteOrEdit(
	ctx context.Context,
	userID, botID, runID, instanceID, approvalID, approvalToken, callID, toolName string,
	rawArgs json.RawMessage,
	expectedHash string,
	permMode protocol.ClientPermissionMode,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	var (
		targetPath string
		normArgs   json.RawMessage
		valErr     error
	)
	if toolName == "file_write" {
		var a fileWriteArgs
		a, normArgs, valErr = parseAndValidateFileWriteArgs(rawArgs)
		targetPath = a.Path
		if expectedHash == "" {
			expectedHash = a.ExpectedHash
		}
	} else {
		var a fileEditArgs
		a, normArgs, valErr = parseAndValidateFileEditArgs(rawArgs)
		targetPath = a.Path
		if expectedHash == "" {
			expectedHash = a.ExpectedHash
		}
	}
	if valErr != nil {
		return agent.ToolExecutionResult{
			Content: valErr.Error(),
			IsError: true,
		}, nil
	}

	if callID == "" {
		callID = toolName + "_" + uuid.NewString()
	}
	res, err := p.hub.InvokeTool(ctx, userID, instanceID, protocol.WSToolInvokePayload{
		CallID:         callID,
		ApprovalID:     approvalID,
		ApprovalToken:  approvalToken,
		BotID:          botID,
		RunID:          runID,
		ToolName:       toolName,
		Mode:           protocol.WSToolInvokeModeCommit,
		ExpectedHash:   expectedHash,
		Arguments:      normArgs,
		TimeoutMs:      int(FileWriteTimeout.Milliseconds()),
		PermissionMode: permMode.Normalize(),
	}, FileWriteTimeout, onProgress)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "写入文件失败",
			IsError: true,
		}, err
	}
	if !res.OK {
		msg := firstNonEmpty(res.ErrorMessage, "本地文件写入失败")
		if toolName == "file_edit" && !strings.Contains(msg, "file_read") {
			msg += " 请先调用 file_read 确认目标文件最新内容与精确上下文后再重试。"
		}
		return agent.ToolExecutionResult{
			Content: msg,
			Summary: msg,
			IsError: true,
		}, nil
	}

	actionLabel := "写入本地文件"
	if toolName == "file_edit" {
		actionLabel = "编辑本地文件"
	}
	revealPath := firstNonEmpty(res.RevealPath, res.TargetRelPath, targetPath)
	summary := firstNonEmpty(res.Summary, fmt.Sprintf("已更新文件：%s（+%d/-%d）", revealPath, res.LinesAdded, res.LinesRemoved))
	content := firstNonEmpty(res.Content, mustMarshalAny(map[string]any{
		"ok":            true,
		"path":          revealPath,
		"lines_added":   res.LinesAdded,
		"lines_removed": res.LinesRemoved,
		"summary":       summary,
	}))

	return agent.ToolExecutionResult{
		Content:      content,
		Summary:      summary,
		CapsuleMode:  agent.CapsuleModeReceipt,
		ActionLabel:  actionLabel,
		LinesAdded:   res.LinesAdded,
		LinesRemoved: res.LinesRemoved,
		DiffPreview:  res.DiffPreview,
		RevealPath:   revealPath,
		DurationMs:   res.DurationMs,
	}, nil
}

func (p *ClientToolProvider) execShellExec(
	ctx context.Context,
	userID, botID, runID, instanceID, approvalID, approvalToken, callID string,
	rawArgs json.RawMessage,
	permMode protocol.ClientPermissionMode,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	args, normArgs, valErr := parseAndValidateShellExecArgs(rawArgs)
	if valErr != nil {
		return agent.ToolExecutionResult{
			Content: valErr.Error(),
			IsError: true,
		}, nil
	}
	if callID == "" {
		callID = "sh_" + uuid.NewString()
	}
	rpcTimeout := time.Duration(args.TimeoutSeconds)*time.Second + 5*time.Second
	start := time.Now()
	res, err := p.hub.InvokeTool(ctx, userID, instanceID, protocol.WSToolInvokePayload{
		CallID:         callID,
		ApprovalID:     approvalID,
		ApprovalToken:  approvalToken,
		BotID:          botID,
		RunID:          runID,
		ToolName:       "shell_exec",
		Arguments:      normArgs,
		TimeoutMs:      args.TimeoutSeconds * 1000,
		PermissionMode: permMode.Normalize(),
	}, rpcTimeout, onProgress)
	elapsedMs := time.Since(start).Milliseconds()
	if err != nil {
		return agent.ToolExecutionResult{
			Content:    formatClientInvokeError(err),
			Summary:    formatClientInvokeError(err),
			IsError:    true,
			DurationMs: elapsedMs,
		}, err
	}

	durMs := res.DurationMs
	if durMs <= 0 {
		durMs = elapsedMs
	}
	exitCode := res.ExitCode
	if exitCode == nil {
		if v, ok := intPtrFromMap(res.UIMeta, "exit_code"); ok {
			exitCode = v
		}
	}
	if !res.OK {
		msg := firstNonEmpty(res.ErrorMessage, "本机命令执行失败")
		outContent := firstNonEmpty(res.Content, msg)
		outPreview := firstNonEmpty(res.OutputPreview, buildOutputPreview(outContent))
		return agent.ToolExecutionResult{
			Content:         outContent,
			Summary:         firstNonEmpty(res.Summary, msg),
			IsError:         true,
			CapsuleMode:     agent.CapsuleModeReceipt,
			ActionLabel:     "执行本机命令",
			ExitCode:        exitCode,
			DurationMs:      durMs,
			OutputPreview:   outPreview,
			OutputTruncated: res.OutputTruncated,
		}, nil
	}

	if res.SessionID != "" {
		p.registerShellSessionOwner(res.SessionID, userID, botID, instanceID)
	}
	outContent := res.Content
	if outContent == "" && res.SessionID != "" {
		outContent = mustMarshalAny(map[string]any{
			"ok":         true,
			"session_id": res.SessionID,
			"status":     "running",
			"summary":    firstNonEmpty(res.Summary, "命令已在后台启动"),
		})
	}
	if outContent == "" {
		outContent = "(命令执行完成，无输出)"
	}
	outPreview := firstNonEmpty(res.OutputPreview, buildOutputPreview(outContent))
	summary := firstNonEmpty(res.Summary, formatShellSummary(exitCode, durMs, res.SessionID))

	return agent.ToolExecutionResult{
		Content:         outContent,
		Summary:         summary,
		CapsuleMode:     agent.CapsuleModeReceipt,
		ActionLabel:     "执行本机命令",
		ExitCode:        exitCode,
		DurationMs:      durMs,
		OutputPreview:   outPreview,
		OutputTruncated: res.OutputTruncated,
	}, nil
}

func (p *ClientToolProvider) execShellOutput(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	var args struct {
		SessionID  string `json:"session_id"`
		Cursor     int64  `json:"cursor,omitempty"`
		LimitBytes int    `json:"limit_bytes,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{Content: fmt.Sprintf("shell_output 参数无效：%v", err), IsError: true}, nil
	}
	args.SessionID = strings.TrimSpace(args.SessionID)
	if args.SessionID == "" {
		return agent.ToolExecutionResult{Content: "shell_output 缺少必填参数 session_id", IsError: true}, nil
	}
	if err := p.verifyShellSessionOwner(args.SessionID, execCtx.UserID, execCtx.BotID, execCtx.ClientInstanceID); err != nil {
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, nil
	}
	if args.LimitBytes <= 0 || args.LimitBytes > 65536 {
		args.LimitBytes = 30000
	}
	normArgs, _ := json.Marshal(args)
	wsCallID := firstNonEmpty(call.ID, "shout_"+uuid.NewString())
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "shell_output",
		Arguments: normArgs,
		TimeoutMs: int(ShellControlTimeout.Milliseconds()),
	}, ShellControlTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{Content: formatClientInvokeError(err), Summary: "读取命令输出失败", IsError: true}, nil
	}
	if !res.OK {
		return agent.ToolExecutionResult{Content: firstNonEmpty(res.ErrorMessage, "读取命令输出失败"), IsError: true}, nil
	}
	return agent.ToolExecutionResult{
		Content:     firstNonEmpty(res.Content, "(暂无新输出)"),
		Summary:     firstNonEmpty(res.Summary, "已获取命令输出"),
		CapsuleMode: agent.CapsuleModeHidden,
		ExitCode:    res.ExitCode,
		DurationMs:  res.DurationMs,
	}, nil
}

func (p *ClientToolProvider) execShellKill(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	var args struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{Content: fmt.Sprintf("shell_kill 参数无效：%v", err), IsError: true}, nil
	}
	args.SessionID = strings.TrimSpace(args.SessionID)
	if args.SessionID == "" {
		return agent.ToolExecutionResult{Content: "shell_kill 缺少必填参数 session_id", IsError: true}, nil
	}
	if err := p.verifyShellSessionOwner(args.SessionID, execCtx.UserID, execCtx.BotID, execCtx.ClientInstanceID); err != nil {
		return agent.ToolExecutionResult{Content: err.Error(), IsError: true}, nil
	}
	normArgs, _ := json.Marshal(args)
	wsCallID := firstNonEmpty(call.ID, "shkill_"+uuid.NewString())
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "shell_kill",
		Arguments: normArgs,
		TimeoutMs: int(ShellControlTimeout.Milliseconds()),
	}, ShellControlTimeout, nil)
	if err != nil {
		return agent.ToolExecutionResult{Content: formatClientInvokeError(err), Summary: "停止命令失败", IsError: true}, nil
	}
	if !res.OK {
		return agent.ToolExecutionResult{Content: firstNonEmpty(res.ErrorMessage, "停止命令失败"), IsError: true}, nil
	}
	p.deleteShellSessionOwner(args.SessionID)
	summary := firstNonEmpty(res.Summary, fmt.Sprintf("已停止后台命令会话 %s", args.SessionID))
	return agent.ToolExecutionResult{
		Content:     firstNonEmpty(res.Content, mustMarshalAny(map[string]any{"ok": true, "session_id": args.SessionID, "stopped": true})),
		Summary:     summary,
		CapsuleMode: agent.CapsuleModeReceipt,
		ActionLabel: "停止本机命令",
		DurationMs:  res.DurationMs,
	}, nil
}

func normalizeOperationKind(raw, toolName string, uiMeta map[string]any) string {
	k := strings.ToLower(strings.TrimSpace(firstNonEmpty(raw, stringFromMap(uiMeta, "operation_kind"))))
	switch k {
	case "create", "edit", "overwrite":
		return k
	default:
		if toolName == "file_edit" {
			return "edit"
		}
		return "overwrite"
	}
}

func stringFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func intFromMap(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func intPtrFromMap(m map[string]any, key string) (*int, bool) {
	if m == nil {
		return nil, false
	}
	switch v := m[key].(type) {
	case int:
		cp := v
		return &cp, true
	case int64:
		cp := int(v)
		return &cp, true
	case float64:
		cp := int(v)
		return &cp, true
	}
	return nil, false
}

func buildOutputPreview(content string) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	preview, _, _ := agent.TruncateToolOutput3070(content, MaxOutputPreviewRune, "")
	return preview
}

func formatShellSummary(exitCode *int, durMs int64, sessionID string) string {
	if sessionID != "" && exitCode == nil {
		return fmt.Sprintf("已在后台启动命令（会话 %s）", sessionID)
	}
	if exitCode != nil {
		if *exitCode == 0 {
			return fmt.Sprintf("命令执行成功（退出码 0，耗时 %dms）", durMs)
		}
		return fmt.Sprintf("命令已退出（退出码 %d，耗时 %dms）", *exitCode, durMs)
	}
	return fmt.Sprintf("命令执行完成（耗时 %dms）", durMs)
}

func mustMarshalAny(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
