package clienttools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	BrowserToolSourceKey     = "client:browser"
	BrowserToolServiceLabel  = "浏览器操作"
	BrowserActionTimeout     = 30 * time.Second
	BrowserNavigateTimeout   = 45 * time.Second
	BrowserUploadTimeout     = 45 * time.Second
	BrowserWaitMaxSeconds                 = 30
	BrowserMaxUploadFiles                 = 10
	BrowserReadOnlyErrorCode              = "BROWSER_READONLY_FALLBACK"
	BrowserExtensionNotConnectedErrorCode = "extension_not_connected"
)

var browserResultTagRe = regexp.MustCompile(`(?i)<\s*/?\s*browser_result\b[^>]*>`)

// stripInvisibleTagChars removes zero-width and soft-hyphen formatting runes that could split
// `<browser_result>` delimiters across characters to bypass tag escaping.
func stripInvisibleTagChars(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\u200B', '\u200C', '\u200D', '\u2060', '\uFEFF', '\u00AD':
			return -1
		default:
			return r
		}
	}, s)
}

// IsBrowserTool reports whether toolName is one of the 13 V4.4 browser automation tools.
func IsBrowserTool(toolName string) bool {
	switch strings.TrimSpace(toolName) {
	case "browser_navigate", "browser_snapshot", "browser_screenshot", "browser_scroll",
		"browser_click", "browser_type", "browser_press_key", "browser_select",
		"browser_wait_for", "browser_back", "browser_tabs",
		"browser_upload_file", "browser_request_human":
		return true
	default:
		return false
	}
}

// IsBrowserReadOnlyAllowed reports whether toolName is permitted when desktop browser_mode
// is readonly_fallback (WKWebView read-only preview before managed runtime is installed).
func IsBrowserReadOnlyAllowed(toolName string) bool {
	switch strings.TrimSpace(toolName) {
	case "browser_navigate", "browser_snapshot", "browser_screenshot", "browser_scroll":
		return true
	default:
		return false
	}
}

// WrapBrowserResult isolates untrusted webpage payloads in a strict <browser_result> delimiter
// and escapes any inner opening or closing browser_result tags (including case/whitespace/attribute
// variants and zero-width character obfuscation) to prevent prompt-injection tag breakout.
func WrapBrowserResult(origin, content string) string {
	cleanOrigin := normalizeOrigin(origin)
	if cleanOrigin == "" {
		cleanOrigin = "unknown"
	}
	normalized := stripInvisibleTagChars(content)
	safeContent := browserResultTagRe.ReplaceAllStringFunc(normalized, func(match string) string {
		if len(match) > 0 && match[0] == '<' {
			return "&lt;" + match[1:]
		}
		return match
	})
	return fmt.Sprintf("<browser_result origin=%q untrusted=\"true\">\n%s\n</browser_result>", cleanOrigin, safeContent)
}

func normalizeOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return scheme + "://" + strings.ToLower(u.Host)
}

func extractOriginFromBrowserPayload(rawContent, fallbackURL string) string {
	var parsed struct {
		Origin string `json:"origin"`
		URL    string `json:"url"`
	}
	if json.Unmarshal([]byte(rawContent), &parsed) == nil {
		if o := normalizeOrigin(parsed.Origin); o != "" {
			return o
		}
		if o := normalizeOrigin(parsed.URL); o != "" {
			return o
		}
	}
	if o := normalizeOrigin(fallbackURL); o != "" {
		return o
	}
	return "unknown"
}

func validateBrowserURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("url is required")
	}
	// Strictly allow public http/https URLs; reject file://, javascript:, data:, chrome://,
	// embedded credentials, loopback, private LAN CIDRs, link-local, metadata, and sensitive ports.
	u, err := ssrfguard.ValidateURL(trimmed, ssrfguard.Options{
		AllowPrivate:      false,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		return "", fmt.Errorf("blocked browser navigation URL: %s", ssrfguard.UserMessageForLocale(err, protocol.LocaleEn))
	}
	return u.String(), nil
}

func browserToolsDescriptors() []agent.ToolDescriptor {
	return []agent.ToolDescriptor{
		{
			ID:             "browser_navigate",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot", "browser_click", "browser_type", "browser_scroll"},
			DisplayLabel:   "open webpage in browser",
			RunningLabel:   "正在浏览器中打开网页",
			ActionLabel:    "打开网页",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "navigate", "open", "url", "webpage", "spa", "website", "浏览器", "打开网页", "访问网页",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_navigate",
				Description: "Navigate the desktop browser to a public http/https URL and return an accessibility snapshot of the loaded page. Use this when web_fetch fails on JavaScript SPAs, bot protection, or pages requiring login.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url": map[string]any{
							"type":        "string",
							"description": "Public http:// or https:// URL to open.",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID; uses the active tab if omitted.",
						},
						"wait_until": map[string]any{
							"type":        "string",
							"enum":        []string{"load", "domcontentloaded", "networkidle"},
							"description": "Page readiness condition before capturing snapshot (default 'domcontentloaded').",
						},
					},
					"required": []string{"url"},
				},
			},
		},
		{
			ID:             "browser_snapshot",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_click", "browser_type", "browser_scroll"},
			DisplayLabel:   "read page accessibility tree",
			RunningLabel:   "正在读取网页结构",
			ActionLabel:    "读取网页结构",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "snapshot", "dom", "accessibility", "tree", "elements", "read page", "网页结构", "页面快照",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_snapshot",
				Description: "Capture a compact, numbered accessibility tree snapshot of the current webpage with interactive element refs (e.g. e1, e2) for clicking or typing.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID; uses the active tab if omitted.",
						},
						"max_lines": map[string]any{
							"type":        "integer",
							"description": "Maximum number of accessibility tree lines to return (default 200, max 400).",
							"default":     200,
						},
						"start_line": map[string]any{
							"type":        "integer",
							"description": "1-based starting line offset for paginated snapshots (default 1).",
							"default":     1,
						},
						"interactive_only": map[string]any{
							"type":        "boolean",
							"description": "When true, return only interactive controls (buttons, links, inputs).",
							"default":     false,
						},
					},
				},
			},
		},
		{
			ID:             "browser_screenshot",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "capture browser screenshot",
			RunningLabel:   "正在截取网页画面",
			ActionLabel:    "截取网页画面",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "screenshot", "visual", "image", "capture", "网页截图", "页面截图",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_screenshot",
				Description: "Capture a visual screenshot of the current browser viewport. Available only when the active model supports vision; prefer browser_snapshot for structured reading.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
						"full_page": map[string]any{
							"type":        "boolean",
							"description": "Capture the full scrollable page when true (default false for viewport only).",
							"default":     false,
						},
					},
				},
			},
		},
		{
			ID:             "browser_scroll",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "scroll webpage",
			RunningLabel:   "正在滚动网页",
			ActionLabel:    "滚动网页",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "scroll", "page down", "page up", "滚动", "翻页",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_scroll",
				Description: "Scroll the webpage viewport or a specific container element and return the updated accessibility snapshot.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"direction": map[string]any{
							"type":        "string",
							"enum":        []string{"down", "up", "left", "right"},
							"description": "Scroll direction (default 'down').",
							"default":     "down",
						},
						"amount": map[string]any{
							"type":        "integer",
							"description": "Scroll distance in pixels (default 600, max 4000).",
							"default":     600,
						},
						"ref": map[string]any{
							"type":        "string",
							"description": "Optional element ref to scroll into view or scroll inside.",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
				},
			},
		},
		{
			ID:             "browser_click",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot", "browser_type"},
			DisplayLabel:   "click webpage element",
			RunningLabel:   "正在点击网页元素",
			ActionLabel:    "点击网页元素",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "click", "button", "link", "tap", "点击", "按钮",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_click",
				Description: "Click an interactive element identified by its ref from the latest browser_snapshot.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref": map[string]any{
							"type":        "string",
							"description": "Element reference ID from browser_snapshot (e.g. 'e12').",
						},
						"button": map[string]any{
							"type":        "string",
							"enum":        []string{"left", "right", "middle"},
							"description": "Mouse button to click (default 'left').",
							"default":     "left",
						},
						"double_click": map[string]any{
							"type":        "boolean",
							"description": "Perform a double click when true.",
							"default":     false,
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
					"required": []string{"ref"},
				},
			},
		},
		{
			ID:             "browser_type",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot", "browser_click", "browser_press_key"},
			DisplayLabel:   "type into webpage input",
			RunningLabel:   "正在输入网页内容",
			ActionLabel:    "输入网页内容",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "type", "input", "fill", "form", "text", "输入", "填写", "表单",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_type",
				Description: "Type text into an editable element identified by its ref from browser_snapshot. Never ask for or type user passwords or payment details; call browser_request_human instead.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref": map[string]any{
							"type":        "string",
							"description": "Input element reference ID from browser_snapshot.",
						},
						"text": map[string]any{
							"type":        "string",
							"description": "Text to enter into the input field.",
						},
						"clear": map[string]any{
							"type":        "boolean",
							"description": "Clear existing text before typing (default true).",
							"default":     true,
						},
						"submit": map[string]any{
							"type":        "boolean",
							"description": "Press Enter after typing when true.",
							"default":     false,
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
					"required": []string{"ref", "text"},
				},
			},
		},
		{
			ID:             "browser_press_key",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "press keyboard key in browser",
			RunningLabel:   "正在发送浏览器按键",
			ActionLabel:    "浏览器按键",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "key", "press", "enter", "escape", "tab", "keyboard", "按键", "回车",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_press_key",
				Description: "Press a keyboard key or shortcut (e.g. 'Enter', 'Escape', 'Tab', 'ArrowDown') in the active browser page or focused element.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"key": map[string]any{
							"type":        "string",
							"description": "Key name (e.g. 'Enter', 'Escape', 'Tab', 'Backspace', 'ArrowDown').",
						},
						"ref": map[string]any{
							"type":        "string",
							"description": "Optional element ref to focus before pressing the key.",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
					"required": []string{"key"},
				},
			},
		},
		{
			ID:             "browser_select",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "select dropdown option",
			RunningLabel:   "正在选择网页下拉项",
			ActionLabel:    "选择下拉项",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "select", "dropdown", "option", "下拉", "选择",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_select",
				Description: "Choose an option in a <select> dropdown element by value or visible label.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref": map[string]any{
							"type":        "string",
							"description": "Select element reference ID from browser_snapshot.",
						},
						"value": map[string]any{
							"type":        "string",
							"description": "Option value attribute to select.",
						},
						"label": map[string]any{
							"type":        "string",
							"description": "Visible option text to select if value is omitted.",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
					"required": []string{"ref"},
				},
			},
		},
		{
			ID:             "browser_wait_for",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "wait for webpage condition",
			RunningLabel:   "正在等待网页加载",
			ActionLabel:    "等待网页加载",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "wait", "loading", "selector", "text", "等待",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_wait_for",
				Description: "Wait up to 30 seconds for specific text, a CSS selector, or a URL substring to appear in the browser page.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"text": map[string]any{
							"type":        "string",
							"description": "Visible text to wait for on the page.",
						},
						"selector": map[string]any{
							"type":        "string",
							"description": "CSS selector to wait for.",
						},
						"url_contains": map[string]any{
							"type":        "string",
							"description": "Substring expected to appear in the current URL.",
						},
						"timeout_seconds": map[string]any{
							"type":        "integer",
							"description": "Maximum wait duration in seconds (default 10, max 30).",
							"default":     10,
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
				},
			},
		},
		{
			ID:             "browser_back",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "navigate browser back",
			RunningLabel:   "正在返回上一页",
			ActionLabel:    "返回上一页",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "back", "previous", "history", "后退", "上一页",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_back",
				Description: "Navigate back to the previous page in the current browser tab history.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
				},
			},
		},
		{
			ID:             "browser_tabs",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL1Read,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot", "browser_navigate"},
			DisplayLabel:   "manage browser tabs",
			RunningLabel:   "正在管理浏览器标签页",
			ActionLabel:    "管理标签页",
			CapsuleMode:    agent.CapsuleModeReadGroup,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "tab", "tabs", "switch", "close", "new tab", "标签页", "切换标签",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_tabs",
				Description: "List open browser tabs, open a new tab, switch active tab, or close a tab.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"action": map[string]any{
							"type":        "string",
							"enum":        []string{"list", "new", "switch", "close"},
							"description": "Tab management action: 'list', 'new', 'switch', or 'close'.",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Target tab ID for 'switch' or 'close'.",
						},
						"url": map[string]any{
							"type":        "string",
							"description": "Optional public http/https URL when action='new'.",
						},
					},
					"required": []string{"action"},
				},
			},
		},
		{
			ID:               "browser_upload_file",
			Source:           agent.ToolSourceBuiltinClient,
			SourceKey:        BrowserToolSourceKey,
			Target:           agent.ExecutionTargetClient,
			RiskLevel:        agent.RiskL3Exec,
			AlwaysLoaded:     false,
			RequiresApproval: true,
			CompanionTools:   []string{"browser_snapshot"},
			DisplayLabel:     "upload local file to webpage",
			RunningLabel:     "正在上传本地文件到网页",
			ActionLabel:      "上传文件到网页",
			CapsuleMode:      agent.CapsuleModeApproval,
			DomainGroup:      "Browser",
			SearchKeywords: []string{
				"browser", "upload", "file", "attach", "input file", "上传文件", "附件上传",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_upload_file",
				Description: "Attach one or more local files inside authorized directories to a webpage file input element. Always requires explicit user confirmation before uploading; sensitive credential files are permanently blocked.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref": map[string]any{
							"type":        "string",
							"description": "File input element reference ID from browser_snapshot.",
						},
						"files": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string"},
							"description": "List of local file paths (within authorized directories) to upload (max 10).",
						},
						"site_origin": map[string]any{
							"type":        "string",
							"description": "Origin of the target website receiving the upload (e.g. 'https://example.com').",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional target tab ID.",
						},
					},
					"required": []string{"ref", "files"},
				},
			},
		},
		{
			ID:             "browser_request_human",
			Source:         agent.ToolSourceBuiltinClient,
			SourceKey:      BrowserToolSourceKey,
			Target:         agent.ExecutionTargetClient,
			RiskLevel:      agent.RiskL0UI,
			AlwaysLoaded:   false,
			CompanionTools: []string{"browser_snapshot"},
			DisplayLabel:   "request human takeover in browser",
			RunningLabel:   "正在请求人工接管浏览器",
			ActionLabel:    "请求人工接管",
			CapsuleMode:    agent.CapsuleModeHidden,
			DomainGroup:    "Browser",
			SearchKeywords: []string{
				"browser", "human", "handoff", "login", "captcha", "payment", "confirm", "qr", "人工接管", "登录", "验证码", "支付",
			},
			Definition: llm.ToolDefinition{
				Name:        "browser_request_human",
				Description: "Pause browser automation and hand control to the user when login, QR code scanning, CAPTCHA verification, payment, or sensitive final confirmation is required. Resumes automatically once the user completes the step.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"kind": map[string]any{
							"type":        "string",
							"enum":        []string{"login", "captcha", "payment", "confirm", "other"},
							"description": "Handoff category: 'login', 'captcha', 'payment', 'confirm', or 'other'.",
						},
						"reason": map[string]any{
							"type":        "string",
							"description": "Clear, concise explanation of what the user needs to complete in the browser.",
						},
						"url": map[string]any{
							"type":        "string",
							"description": "Current webpage URL where human action is needed.",
						},
						"tab_id": map[string]any{
							"type":        "string",
							"description": "Optional tab ID currently requiring user action.",
						},
						"session_epoch": map[string]any{
							"type":        "integer",
							"description": "Optional current browser session epoch integer.",
						},
					},
					"required": []string{"kind", "reason"},
				},
			},
		},
	}
}

type browserUploadFileArgs struct {
	Ref        string   `json:"ref"`
	Files      []string `json:"files"`
	SiteOrigin string   `json:"site_origin,omitempty"`
	TabID      string   `json:"tab_id,omitempty"`
}

func parseAndValidateBrowserUploadArgs(raw json.RawMessage) (browserUploadFileArgs, json.RawMessage, error) {
	var args browserUploadFileArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return browserUploadFileArgs{}, nil, fmt.Errorf("browser_upload_file invalid JSON arguments: %w", err)
	}
	args.Ref = strings.TrimSpace(args.Ref)
	if args.Ref == "" {
		return browserUploadFileArgs{}, nil, fmt.Errorf("ref is required")
	}
	if len(args.Files) == 0 {
		return browserUploadFileArgs{}, nil, fmt.Errorf("files is required (at least one file path)")
	}
	if len(args.Files) > BrowserMaxUploadFiles {
		return browserUploadFileArgs{}, nil, fmt.Errorf("cannot upload more than %d files at once", BrowserMaxUploadFiles)
	}
	cleaned := make([]string, 0, len(args.Files))
	for _, rawPath := range args.Files {
		p := strings.TrimSpace(rawPath)
		if err := validateFilePathServerSide(p, false); err != nil {
			return browserUploadFileArgs{}, nil, fmt.Errorf("file %q rejected: %w", filepath.Base(p), err)
		}
		cleaned = append(cleaned, p)
	}
	args.Files = cleaned
	args.SiteOrigin = normalizeOrigin(args.SiteOrigin)
	args.TabID = strings.TrimSpace(args.TabID)
	norm, _ := json.Marshal(args)
	return args, norm, nil
}

func redactedUploadFileNames(files []string) string {
	names := make([]string, 0, len(files))
	for _, p := range files {
		// Strictly emit basename only — never leak full local directory paths into approval cards or sync_events.
		base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))
		if base == "" || base == "." || base == "/" {
			base = "(file)"
		}
		names = append(names, base)
	}
	return strings.Join(names, ", ")
}

func (p *ClientToolProvider) inspectBrowserTool(
	_ context.Context,
	execCtx agent.ExecutionContext,
	caps *protocol.ClientCapabilitiesDTO,
	call llm.ToolCall,
) (agent.ToolCallInspection, bool) {
	if !IsBrowserTool(call.Name) {
		return agent.ToolCallInspection{}, false
	}
	if caps == nil || !caps.BrowserAutomation {
		return agent.ToolCallInspection{}, false
	}
	// If in readonly_fallback mode and tool is non-readonly, bypass approval cards so Execute returns BROWSER_READONLY_FALLBACK.
	if caps.BrowserMode == protocol.BrowserModeReadOnlyFallback && !IsBrowserReadOnlyAllowed(call.Name) {
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        BrowserToolSourceKey,
			ServiceLabel:     BrowserToolServiceLabel,
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true
	}

	switch call.Name {
	case "browser_upload_file":
		args, _, err := parseAndValidateBrowserUploadArgs(call.Arguments)
		if err != nil {
			errPayload, _ := json.Marshal(map[string]any{
				"ok":              false,
				"precheck_failed": true,
				"error_code":      "validation_error",
				"error":           err.Error(),
			})
			return agent.ToolCallInspection{
				Found:            true,
				SourceKey:        BrowserToolSourceKey,
				ServiceLabel:     BrowserToolServiceLabel,
				CapsuleMode:      agent.CapsuleModeApproval,
				RequiresApproval: false,
				ExecutionTarget:  string(agent.ExecutionTargetClient),
				ClientInstanceID: execCtx.ClientInstanceID,
				PrecheckError:    string(errPayload),
			}, true
		}
		siteLabel := args.SiteOrigin
		if siteLabel == "" {
			siteLabel = "当前网页"
		}
		redactedNames := redactedUploadFileNames(args.Files)
		// ALWAYS requires explicit approval even under allow_all; RiskDestructive disables remember-for-turn and verbal approval.
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        BrowserToolSourceKey,
			ServiceLabel:     BrowserToolServiceLabel,
			DisplayStatus:    "正在上传本地文件到网页",
			RunningLabel:     "正在上传本地文件到网页",
			ActionLabel:      "上传文件到网页",
			CapsuleMode:      agent.CapsuleModeApproval,
			RequiresApproval: true,
			RiskLevel:        protocol.ToolApprovalRiskDestructive,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
			HumanTitle:       "上传本地文件到网页",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "目标站点", Value: siteLabel},
				{Label: "上传文件", Value: fmt.Sprintf("%s（共 %d 个）", redactedNames, len(args.Files))},
			},
			UIMeta: map[string]any{
				"tool":        "browser_upload_file",
				"site_origin": args.SiteOrigin,
				"file_count":  len(args.Files),
				"file_names":  redactedNames,
			},
		}, true

	case "browser_request_human":
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        BrowserToolSourceKey,
			ServiceLabel:     BrowserToolServiceLabel,
			DisplayStatus:    "等待人工接管浏览器",
			RunningLabel:     "等待人工接管浏览器",
			ActionLabel:      "请求人工接管",
			CapsuleMode:      agent.CapsuleModeHidden,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true

	default:
		return agent.ToolCallInspection{
			Found:            true,
			SourceKey:        BrowserToolSourceKey,
			ServiceLabel:     BrowserToolServiceLabel,
			DisplayStatus:    "正在操作浏览器",
			RunningLabel:     "正在操作浏览器",
			ActionLabel:      "浏览器操作",
			CapsuleMode:      agent.CapsuleModeReadGroup,
			RequiresApproval: false,
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: execCtx.ClientInstanceID,
		}, true
	}
}

func browserExtensionNotConnectedErrorResult(origin, msg, actionLabel string) agent.ToolExecutionResult {
	if strings.TrimSpace(actionLabel) == "" {
		actionLabel = "浏览器操作"
	}
	return agent.ToolExecutionResult{
		Content:       WrapBrowserResult(origin, msg),
		Summary:       "日常浏览器扩展尚未连接",
		IsError:       true,
		ErrorCode:     BrowserExtensionNotConnectedErrorCode,
		CapsuleMode:   agent.CapsuleModeReceipt,
		ActionLabel:   actionLabel,
		TaintsWeb:     true,
		TaintedOrigin: origin,
	}
}

func browserReadOnlyErrorResult(toolName string) agent.ToolExecutionResult {
	payload, _ := json.Marshal(map[string]any{
		"ok":         false,
		"error_code": BrowserReadOnlyErrorCode,
		"tool":       toolName,
		"error":      fmt.Sprintf("Browser is currently in read-only fallback mode (%s). Tool %q requires a full browser engine (local Chrome/Edge or managed Chrome for Testing). Only browser_navigate, browser_snapshot, browser_screenshot, and browser_scroll are available until the user enables or installs a full browser runtime.", protocol.BrowserModeReadOnlyFallback, toolName),
	})
	return agent.ToolExecutionResult{
		Content:     string(payload),
		Summary:     "当前仅支持只读网页浏览",
		IsError:     true,
		ErrorCode:   BrowserReadOnlyErrorCode,
		CapsuleMode: agent.CapsuleModeReceipt,
		ActionLabel: "浏览器操作",
	}
}

func (p *ClientToolProvider) executeBrowserTool(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	liveCaps *protocol.ClientCapabilitiesDTO,
	call llm.ToolCall,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error, bool) {
	if !IsBrowserTool(call.Name) {
		return agent.ToolExecutionResult{}, nil, false
	}
	if liveCaps != nil && liveCaps.BrowserMode == protocol.BrowserModeReadOnlyFallback && !IsBrowserReadOnlyAllowed(call.Name) {
		return browserReadOnlyErrorResult(call.Name), nil, true
	}

	switch call.Name {
	case "browser_request_human":
		res, err := p.execBrowserRequestHuman(call)
		return res, err, true

	case "browser_screenshot":
		res, err := p.execBrowserScreenshot(ctx, execCtx, call, onProgress)
		return res, err, true

	case "browser_navigate":
		res, err := p.execBrowserNavigate(ctx, execCtx, call, onProgress)
		return res, err, true

	case "browser_tabs":
		res, err := p.execBrowserTabs(ctx, execCtx, call, onProgress)
		return res, err, true

	case "browser_wait_for":
		res, err := p.execBrowserWaitFor(ctx, execCtx, call, onProgress)
		return res, err, true

	case "browser_upload_file":
		// Should always go through approval card; if invoked directly (e.g. unit test), validate strictly.
		res, err := p.execBrowserUploadFile(ctx, execCtx.UserID, execCtx.BotID, execCtx.RunID, execCtx.ClientInstanceID, "", call.ID, call.Arguments, onProgress)
		return res, err, true

	default:
		res, err := p.execGenericBrowserAction(ctx, execCtx, call, BrowserActionTimeout, "", onProgress)
		return res, err, true
	}
}

func (p *ClientToolProvider) executeApprovedBrowserTool(
	ctx context.Context,
	approval store.ToolApproval,
	caps *protocol.ClientCapabilitiesDTO,
	runID, instanceID, callID string,
	rawArgs json.RawMessage,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error, bool) {
	if !IsBrowserTool(approval.ToolName) {
		return agent.ToolExecutionResult{}, nil, false
	}
	// Hard block non-readonly browser actions (including browser_upload_file) when the desktop
	// client switched into readonly_fallback mode between approval creation and approval execution.
	if caps != nil && caps.BrowserMode == protocol.BrowserModeReadOnlyFallback && !IsBrowserReadOnlyAllowed(approval.ToolName) {
		return browserReadOnlyErrorResult(approval.ToolName), nil, true
	}
	if approval.ToolName == "browser_upload_file" {
		res, err := p.execBrowserUploadFile(ctx, approval.UserID, approval.BotID, runID, instanceID, approval.ID, callID, rawArgs, onProgress)
		return res, err, true
	}
	return agent.ToolExecutionResult{}, nil, false
}

func (p *ClientToolProvider) execBrowserRequestHuman(call llm.ToolCall) (agent.ToolExecutionResult, error) {
	var args struct {
		Kind         string `json:"kind"`
		Reason       string `json:"reason"`
		URL          string `json:"url"`
		TabID        string `json:"tab_id"`
		SessionEpoch int    `json:"session_epoch"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("browser_request_human invalid JSON arguments: %v", err),
			IsError: true,
		}, nil
	}
	reason := strings.TrimSpace(args.Reason)
	if reason == "" {
		return agent.ToolExecutionResult{
			Content: "browser_request_human requires a non-empty 'reason' explaining what the user needs to do.",
			IsError: true,
		}, nil
	}
	kind, ok := protocol.ParseBrowserHandoffKind(args.Kind)
	if !ok {
		kind = protocol.BrowserHandoffKindOther
	}
	epoch := args.SessionEpoch
	if epoch < 0 {
		epoch = 0
	}
	urlAtPause := strings.TrimSpace(args.URL)
	if urlAtPause != "" {
		if u, err := url.Parse(urlAtPause); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			urlAtPause = ""
		}
	}
	return agent.ToolExecutionResult{
		Content:       "Waiting for human action in browser.",
		CapsuleMode:   agent.CapsuleModeHidden,
		TaintsWeb:     true,
		TaintedOrigin: normalizeOrigin(urlAtPause),
		PendingBrowserHandoff: &agent.PendingBrowserHandoffSpec{
			Kind:         kind,
			Reason:       truncateRunes(reason, 500),
			URLAtPause:   truncateRunes(urlAtPause, 2048),
			TabID:        truncateRunes(strings.TrimSpace(args.TabID), 128),
			SessionEpoch: epoch,
		},
	}, nil
}

func (p *ClientToolProvider) execBrowserNavigate(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	call llm.ToolCall,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	var args struct {
		URL       string `json:"url"`
		TabID     string `json:"tab_id,omitempty"`
		WaitUntil string `json:"wait_until,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("browser_navigate invalid JSON arguments: %v", err),
			IsError: true,
		}, nil
	}
	safeURL, err := validateBrowserURL(args.URL)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: err.Error(),
			Summary: "已拦截不安全的浏览器地址",
			IsError: true,
		}, nil
	}
	args.URL = safeURL
	normArgs, _ := json.Marshal(args)
	callCopy := call
	callCopy.Arguments = normArgs
	return p.execGenericBrowserAction(ctx, execCtx, callCopy, BrowserNavigateTimeout, safeURL, onProgress)
}

func (p *ClientToolProvider) execBrowserTabs(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	call llm.ToolCall,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	var args struct {
		Action string `json:"action"`
		TabID  string `json:"tab_id,omitempty"`
		URL    string `json:"url,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("browser_tabs invalid JSON arguments: %v", err),
			IsError: true,
		}, nil
	}
	args.Action = strings.ToLower(strings.TrimSpace(args.Action))
	switch args.Action {
	case "list", "new", "switch", "close":
	default:
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("browser_tabs action must be list, new, switch, or close; got %q", args.Action),
			IsError: true,
		}, nil
	}
	if args.Action == "new" && strings.TrimSpace(args.URL) != "" {
		safeURL, err := validateBrowserURL(args.URL)
		if err != nil {
			return agent.ToolExecutionResult{
				Content: err.Error(),
				Summary: "已拦截不安全的浏览器地址",
				IsError: true,
			}, nil
		}
		args.URL = safeURL
	}
	normArgs, _ := json.Marshal(args)
	callCopy := call
	callCopy.Arguments = normArgs
	return p.execGenericBrowserAction(ctx, execCtx, callCopy, BrowserActionTimeout, args.URL, onProgress)
}

func (p *ClientToolProvider) execBrowserWaitFor(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	call llm.ToolCall,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	var args struct {
		Text           string `json:"text,omitempty"`
		Selector       string `json:"selector,omitempty"`
		URLContains    string `json:"url_contains,omitempty"`
		TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
		TabID          string `json:"tab_id,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("browser_wait_for invalid JSON arguments: %v", err),
			IsError: true,
		}, nil
	}
	if args.TimeoutSeconds <= 0 {
		args.TimeoutSeconds = 10
	}
	if args.TimeoutSeconds > BrowserWaitMaxSeconds {
		args.TimeoutSeconds = BrowserWaitMaxSeconds
	}
	normArgs, _ := json.Marshal(args)
	callCopy := call
	callCopy.Arguments = normArgs
	timeout := time.Duration(args.TimeoutSeconds+10) * time.Second
	return p.execGenericBrowserAction(ctx, execCtx, callCopy, timeout, "", onProgress)
}

func (p *ClientToolProvider) execBrowserScreenshot(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	call llm.ToolCall,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	// Vision pre-guard BEFORE WS RPC: strip/skip screenshot on non-vision models and suggest browser_snapshot.
	if !execCtx.Model.SupportsVision {
		return agent.ToolExecutionResult{
			Content: "The active model does not support vision (supports_vision=false), so browser screenshots cannot be inspected. Call browser_snapshot to read the page accessibility tree instead.",
			Summary: "当前模型不支持视觉识别，请改用网页结构快照",
			IsError: true,
		}, nil
	}
	wsCallID := call.ID
	if wsCallID == "" {
		wsCallID = "bs_" + uuid.NewString()
	}
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  "browser_screenshot",
		Arguments: call.Arguments,
		TimeoutMs: int(BrowserActionTimeout.Milliseconds()),
	}, BrowserActionTimeout, onProgress)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "网页截图未完成",
			IsError: true,
		}, nil
	}
	if !res.OK {
		origin := extractOriginFromBrowserPayload(res.Content, "")
		msg := firstNonEmpty(res.ErrorMessage, "browser screenshot failed")
		if res.ErrorCode == BrowserReadOnlyErrorCode {
			return agent.ToolExecutionResult{
				Content:       WrapBrowserResult(origin, msg),
				Summary:       "当前仅支持只读网页浏览",
				IsError:       true,
				ErrorCode:     BrowserReadOnlyErrorCode,
				CapsuleMode:   agent.CapsuleModeReceipt,
				ActionLabel:   "浏览器操作",
				TaintsWeb:     true,
				TaintedOrigin: origin,
			}, nil
		}
		if strings.EqualFold(strings.TrimSpace(res.ErrorCode), BrowserExtensionNotConnectedErrorCode) {
			return browserExtensionNotConnectedErrorResult(origin, msg, "浏览器操作"), nil
		}
		return agent.ToolExecutionResult{
			Content:       WrapBrowserResult(origin, msg),
			Summary:       "网页截图失败",
			IsError:       true,
			TaintsWeb:     true,
			TaintedOrigin: origin,
		}, nil
	}
	imgBytes, mimeType, err := decodeClientImage(res.ImageBase64, res.MediaType)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("invalid browser screenshot payload from desktop client: %v", err),
			IsError: true,
		}, nil
	}
	origin := extractOriginFromBrowserPayload(res.Content, "")
	rawMeta := strings.TrimSpace(res.Content)
	if rawMeta == "" {
		metaBytes, _ := json.Marshal(map[string]any{
			"ok":         true,
			"bytes":      len(imgBytes),
			"media_type": mimeType,
		})
		rawMeta = string(metaBytes)
	}
	return agent.ToolExecutionResult{
		Content: WrapBrowserResult(origin, rawMeta),
		Summary: firstNonEmpty(res.Summary, "已截取网页画面"),
		Images: []llm.ContentPart{{
			Type:     llm.ContentPartImage,
			MIMEType: mimeType,
			Data:     imgBytes,
		}},
		CapsuleMode:   agent.CapsuleModeReadGroup,
		TaintsWeb:     true,
		TaintedOrigin: origin,
	}, nil
}

func (p *ClientToolProvider) execBrowserUploadFile(
	ctx context.Context,
	userID, botID, runID, instanceID, approvalID, callID string,
	rawArgs json.RawMessage,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	args, normArgs, err := parseAndValidateBrowserUploadArgs(rawArgs)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("browser_upload_file validation failed: %v", err),
			Summary: "文件上传参数校验失败",
			IsError: true,
		}, nil
	}
	if callID == "" {
		callID = "buf_" + uuid.NewString()
	}
	res, err := p.hub.InvokeTool(ctx, userID, instanceID, protocol.WSToolInvokePayload{
		CallID:         callID,
		ApprovalID:     approvalID,
		BotID:          botID,
		RunID:          runID,
		ToolName:       "browser_upload_file",
		Arguments:      normArgs,
		TimeoutMs:      int(BrowserUploadTimeout.Milliseconds()),
		PermissionMode: protocol.ClientPermissionTiered,
	}, BrowserUploadTimeout, onProgress)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "上传文件到网页失败",
			IsError: true,
		}, err
	}
	if !res.OK {
		origin := extractOriginFromBrowserPayload(res.Content, args.SiteOrigin)
		msg := firstNonEmpty(res.ErrorMessage, "browser_upload_file failed")
		if res.ErrorCode == BrowserReadOnlyErrorCode {
			return agent.ToolExecutionResult{
				Content:       WrapBrowserResult(origin, msg),
				Summary:       "当前仅支持只读网页浏览",
				IsError:       true,
				ErrorCode:     BrowserReadOnlyErrorCode,
				CapsuleMode:   agent.CapsuleModeReceipt,
				ActionLabel:   "上传文件到网页",
				TaintsWeb:     true,
				TaintedOrigin: origin,
			}, nil
		}
		if strings.EqualFold(strings.TrimSpace(res.ErrorCode), BrowserExtensionNotConnectedErrorCode) {
			return browserExtensionNotConnectedErrorResult(origin, msg, "上传文件到网页"), nil
		}
		return agent.ToolExecutionResult{
			Content:       WrapBrowserResult(origin, msg),
			Summary:       firstNonEmpty(res.Summary, msg),
			IsError:       true,
			TaintsWeb:     true,
			TaintedOrigin: origin,
		}, nil
	}
	origin := extractOriginFromBrowserPayload(res.Content, args.SiteOrigin)
	rawContent := firstNonEmpty(res.Content, fmt.Sprintf(`{"ok":true,"uploaded_files":%d}`, len(args.Files)))
	return agent.ToolExecutionResult{
		Content:       WrapBrowserResult(origin, rawContent),
		Summary:       firstNonEmpty(res.Summary, fmt.Sprintf("已上传 %d 个文件到网页", len(args.Files))),
		CapsuleMode:   agent.CapsuleModeReceipt,
		ActionLabel:   "上传文件到网页",
		TaintsWeb:     true,
		TaintedOrigin: origin,
	}, nil
}

func (p *ClientToolProvider) execGenericBrowserAction(
	ctx context.Context,
	execCtx agent.ExecutionContext,
	call llm.ToolCall,
	timeout time.Duration,
	fallbackURL string,
	onProgress func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	wsCallID := call.ID
	if wsCallID == "" {
		wsCallID = "br_" + uuid.NewString()
	}
	res, err := p.hub.InvokeTool(ctx, execCtx.UserID, execCtx.ClientInstanceID, protocol.WSToolInvokePayload{
		CallID:    wsCallID,
		BotID:     execCtx.BotID,
		RunID:     execCtx.RunID,
		ToolName:  call.Name,
		Arguments: call.Arguments,
		TimeoutMs: int(timeout.Milliseconds()),
	}, timeout, onProgress)
	if err != nil {
		return agent.ToolExecutionResult{
			Content: formatClientInvokeError(err),
			Summary: "浏览器操作未完成",
			IsError: true,
		}, nil
	}
	if !res.OK {
		origin := extractOriginFromBrowserPayload(res.Content, fallbackURL)
		msg := firstNonEmpty(res.ErrorMessage, fmt.Sprintf("%s failed", call.Name))
		if res.ErrorCode == BrowserReadOnlyErrorCode {
			return agent.ToolExecutionResult{
				Content:       WrapBrowserResult(origin, msg),
				Summary:       "当前仅支持只读网页浏览",
				IsError:       true,
				ErrorCode:     BrowserReadOnlyErrorCode,
				CapsuleMode:   agent.CapsuleModeReceipt,
				ActionLabel:   "浏览器操作",
				TaintsWeb:     true,
				TaintedOrigin: origin,
			}, nil
		}
		if strings.EqualFold(strings.TrimSpace(res.ErrorCode), BrowserExtensionNotConnectedErrorCode) {
			return browserExtensionNotConnectedErrorResult(origin, msg, "浏览器操作"), nil
		}
		return agent.ToolExecutionResult{
			Content:       WrapBrowserResult(origin, msg),
			Summary:       firstNonEmpty(res.Summary, msg),
			IsError:       true,
			TaintsWeb:     true,
			TaintedOrigin: origin,
		}, nil
	}
	rawContent := firstNonEmpty(res.Content, res.Summary, `{"ok":true}`)
	origin := extractOriginFromBrowserPayload(rawContent, fallbackURL)
	return agent.ToolExecutionResult{
		Content:       WrapBrowserResult(origin, rawContent),
		Summary:       firstNonEmpty(res.Summary, "已完成浏览器操作"),
		CapsuleMode:   agent.CapsuleModeReadGroup,
		TaintsWeb:     true,
		TaintedOrigin: origin,
	}, nil
}
