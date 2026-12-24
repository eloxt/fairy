package connector

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	scopeGoogleCalendarEvents = "https://www.googleapis.com/auth/calendar.events"
	scopeGoogleUserInfoEmail  = "https://www.googleapis.com/auth/userinfo.email"
	scopeGoogleGmailReadonly  = "https://www.googleapis.com/auth/gmail.readonly"
	scopeGoogleGmailCompose   = "https://www.googleapis.com/auth/gmail.compose"
	scopeGoogleGmailSend      = "https://www.googleapis.com/auth/gmail.send"
)

type providerMetadata struct {
	Provider    protocol.OAuthProvider
	DisplayName string
}

var adminProviderOrder = []providerMetadata{
	{Provider: protocol.OAuthProviderGoogle, DisplayName: "Google"},
	{Provider: protocol.OAuthProviderNotion, DisplayName: "Notion"},
	{Provider: protocol.OAuthProviderGitHub, DisplayName: "GitHub"},
}

type connectorMeta struct {
	Key         protocol.OAuthConnectorKey
	Provider    protocol.OAuthProvider
	DisplayName string
	Description string
	Scopes      []string
}

var userConnectorOrder = []connectorMeta{
	{
		Key:         protocol.ConnectorGoogleCalendar,
		Provider:    protocol.OAuthProviderGoogle,
		DisplayName: "Google 日历",
		Description: "查看、搜索、创建或修改你的 Google 日历日程",
		Scopes:      []string{scopeGoogleCalendarEvents, scopeGoogleUserInfoEmail},
	},
	{
		Key:         protocol.ConnectorGoogleGmail,
		Provider:    protocol.OAuthProviderGoogle,
		DisplayName: "Gmail",
		Description: "搜索与阅读邮件，或经确认后创建草稿与发送邮件",
		Scopes:      []string{scopeGoogleGmailReadonly, scopeGoogleGmailCompose, scopeGoogleGmailSend, scopeGoogleUserInfoEmail},
	},
	{
		Key:         protocol.ConnectorNotion,
		Provider:    protocol.OAuthProviderNotion,
		DisplayName: "Notion",
		Description: "检索与读取授权页面和数据库，或经确认后写入笔记",
		Scopes:      []string{},
	},
	{
		Key:         protocol.ConnectorGitHub,
		Provider:    protocol.OAuthProviderGitHub,
		DisplayName: "GitHub",
		Description: "查看仓库 Issue、PR、通知与文件内容，或经确认后创建 Issue 与评论",
		Scopes:      []string{"read:user", "notifications", "repo"},
	},
}

func connectorMetaByKey(key protocol.OAuthConnectorKey) (connectorMeta, bool) {
	for _, m := range userConnectorOrder {
		if m.Key == key {
			return m, true
		}
	}
	return connectorMeta{}, false
}

func scopesForConnectorKeys(keys []protocol.OAuthConnectorKey) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, k := range keys {
		meta, ok := connectorMetaByKey(k)
		if !ok {
			continue
		}
		for _, s := range meta.Scopes {
			if _, dup := seen[s]; dup {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// BuiltinToolSpec defines a hardcoded curated connector tool with immutable read/write classification.
type BuiltinToolSpec struct {
	Name             string
	ConnectorKey     protocol.OAuthConnectorKey
	ServiceLabel     string
	Description      string
	Parameters       map[string]any
	RequiresApproval bool
	RiskLevel        protocol.ToolApprovalRiskLevel
	DisplayStatus    string
	HumanTitle       string
}

func (s BuiltinToolSpec) ToLLMDefinition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        s.Name,
		Description: s.Description,
		InputSchema: s.Parameters,
	}
}

var builtinCatalog = []BuiltinToolSpec{
	// --- Google Calendar (Read) ---
	{
		Name:          "google_calendar_list_events",
		ConnectorKey:  protocol.ConnectorGoogleCalendar,
		ServiceLabel:  "Google 日历",
		Description:   "List events from the user's Google Calendar within an optional time range.",
		DisplayStatus: "正在查看 Google 日历…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"calendar_id": map[string]any{"type": "string", "description": "Calendar ID (defaults to 'primary')"},
				"time_min":    map[string]any{"type": "string", "description": "RFC3339 start timestamp"},
				"time_max":    map[string]any{"type": "string", "description": "RFC3339 end timestamp"},
				"max_results": map[string]any{"type": "integer", "description": "Maximum number of events to return (default 20)"},
			},
		},
	},
	{
		Name:          "google_calendar_search_events",
		ConnectorKey:  protocol.ConnectorGoogleCalendar,
		ServiceLabel:  "Google 日历",
		Description:   "Search events in the user's Google Calendar matching a text query.",
		DisplayStatus: "正在搜索 Google 日历…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":       map[string]any{"type": "string", "description": "Search keyword"},
				"calendar_id": map[string]any{"type": "string", "description": "Calendar ID (defaults to 'primary')"},
				"max_results": map[string]any{"type": "integer", "description": "Maximum events to return (default 20)"},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:          "google_calendar_get_event",
		ConnectorKey:  protocol.ConnectorGoogleCalendar,
		ServiceLabel:  "Google 日历",
		Description:   "Get full details of a specific Google Calendar event by ID.",
		DisplayStatus: "正在查看 Google 日历日程详情…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"event_id":    map[string]any{"type": "string", "description": "Event ID"},
				"calendar_id": map[string]any{"type": "string", "description": "Calendar ID (defaults to 'primary')"},
			},
			"required": []string{"event_id"},
		},
	},
	// --- Google Calendar (Write - approval mandatory) ---
	{
		Name:             "google_calendar_create_event",
		ConnectorKey:     protocol.ConnectorGoogleCalendar,
		ServiceLabel:     "Google 日历",
		Description:      "Create a new event in the user's Google Calendar (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "在 Google 日历创建日程",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary":     map[string]any{"type": "string", "description": "Event title"},
				"start_time":  map[string]any{"type": "string", "description": "RFC3339 start time"},
				"end_time":    map[string]any{"type": "string", "description": "RFC3339 end time"},
				"location":    map[string]any{"type": "string", "description": "Optional event location"},
				"description": map[string]any{"type": "string", "description": "Optional event description"},
				"attendees":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional attendee email list"},
				"calendar_id": map[string]any{"type": "string", "description": "Calendar ID (defaults to 'primary')"},
			},
			"required": []string{"summary", "start_time", "end_time"},
		},
	},
	{
		Name:             "google_calendar_update_event",
		ConnectorKey:     protocol.ConnectorGoogleCalendar,
		ServiceLabel:     "Google 日历",
		Description:      "Update an existing event in the user's Google Calendar (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "修改 Google 日历日程",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"event_id":    map[string]any{"type": "string", "description": "Event ID to update"},
				"summary":     map[string]any{"type": "string", "description": "Updated title"},
				"start_time":  map[string]any{"type": "string", "description": "Updated RFC3339 start time"},
				"end_time":    map[string]any{"type": "string", "description": "Updated RFC3339 end time"},
				"location":    map[string]any{"type": "string", "description": "Updated location"},
				"description": map[string]any{"type": "string", "description": "Updated description"},
				"calendar_id": map[string]any{"type": "string", "description": "Calendar ID (defaults to 'primary')"},
			},
			"required": []string{"event_id"},
		},
	},
	{
		Name:             "google_calendar_delete_event",
		ConnectorKey:     protocol.ConnectorGoogleCalendar,
		ServiceLabel:     "Google 日历",
		Description:      "Delete an event from the user's Google Calendar (destructive, requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskDestructive,
		HumanTitle:       "删除 Google 日历日程",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"event_id":    map[string]any{"type": "string", "description": "Event ID to delete"},
				"summary":     map[string]any{"type": "string", "description": "Optional event title for user clarity"},
				"calendar_id": map[string]any{"type": "string", "description": "Calendar ID (defaults to 'primary')"},
			},
			"required": []string{"event_id"},
		},
	},

	// --- Gmail (Read) ---
	{
		Name:          "gmail_search_messages",
		ConnectorKey:  protocol.ConnectorGoogleGmail,
		ServiceLabel:  "Gmail",
		Description:   "Search messages in the user's Gmail mailbox using a Gmail search query.",
		DisplayStatus: "正在搜索 Gmail 邮件…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":       map[string]any{"type": "string", "description": "Gmail search query (e.g. 'from:boss is:unread')"},
				"max_results": map[string]any{"type": "integer", "description": "Maximum messages to return (default 10)"},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:          "gmail_get_message",
		ConnectorKey:  protocol.ConnectorGoogleGmail,
		ServiceLabel:  "Gmail",
		Description:   "Read a specific Gmail message by ID.",
		DisplayStatus: "正在读取 Gmail 邮件…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message_id": map[string]any{"type": "string", "description": "Gmail message ID"},
			},
			"required": []string{"message_id"},
		},
	},
	// --- Gmail (Write - approval mandatory; permanent delete forbidden) ---
	{
		Name:             "gmail_create_draft",
		ConnectorKey:     protocol.ConnectorGoogleGmail,
		ServiceLabel:     "Gmail",
		Description:      "Create an email draft in Gmail (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "在 Gmail 创建邮件草稿",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to":      map[string]any{"type": "string", "description": "Recipient email address(es)"},
				"subject": map[string]any{"type": "string", "description": "Email subject"},
				"body":    map[string]any{"type": "string", "description": "Plain text email body"},
				"cc":      map[string]any{"type": "string", "description": "Optional CC recipient(s)"},
			},
			"required": []string{"to", "subject", "body"},
		},
	},
	{
		Name:             "gmail_send_message",
		ConnectorKey:     protocol.ConnectorGoogleGmail,
		ServiceLabel:     "Gmail",
		Description:      "Send an email through the user's Gmail account (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "通过 Gmail 发送邮件",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to":      map[string]any{"type": "string", "description": "Recipient email address(es)"},
				"subject": map[string]any{"type": "string", "description": "Email subject"},
				"body":    map[string]any{"type": "string", "description": "Plain text email body"},
				"cc":      map[string]any{"type": "string", "description": "Optional CC recipient(s)"},
			},
			"required": []string{"to", "subject", "body"},
		},
	},

	// --- Notion (Read) ---
	{
		Name:          "notion_search",
		ConnectorKey:  protocol.ConnectorNotion,
		ServiceLabel:  "Notion",
		Description:   "Search Notion pages and databases shared with Fairy.",
		DisplayStatus: "正在搜索 Notion 内容…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":     map[string]any{"type": "string", "description": "Search keyword"},
				"page_size": map[string]any{"type": "integer", "description": "Maximum results (default 10)"},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:          "notion_get_page",
		ConnectorKey:  protocol.ConnectorNotion,
		ServiceLabel:  "Notion",
		Description:   "Read a Notion page's properties and content blocks by page ID.",
		DisplayStatus: "正在读取 Notion 页面…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"page_id": map[string]any{"type": "string", "description": "Notion page ID"},
			},
			"required": []string{"page_id"},
		},
	},
	{
		Name:          "notion_query_database",
		ConnectorKey:  protocol.ConnectorNotion,
		ServiceLabel:  "Notion",
		Description:   "Query entries from a Notion database by database ID.",
		DisplayStatus: "正在查询 Notion 数据库…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"database_id": map[string]any{"type": "string", "description": "Notion database ID"},
				"page_size":   map[string]any{"type": "integer", "description": "Maximum entries (default 20)"},
			},
			"required": []string{"database_id"},
		},
	},
	// --- Notion (Write - approval mandatory) ---
	{
		Name:             "notion_create_page",
		ConnectorKey:     protocol.ConnectorNotion,
		ServiceLabel:     "Notion",
		Description:      "Create a new Notion page under a parent page or database (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "在 Notion 创建页面",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"parent_id":   map[string]any{"type": "string", "description": "Parent page ID or database ID"},
				"parent_type": map[string]any{"type": "string", "enum": []string{"page_id", "database_id"}, "description": "Parent type (defaults to page_id)"},
				"title":       map[string]any{"type": "string", "description": "Page title"},
				"content":     map[string]any{"type": "string", "description": "Initial paragraph text content"},
			},
			"required": []string{"parent_id", "title"},
		},
	},
	{
		Name:             "notion_append_blocks",
		ConnectorKey:     protocol.ConnectorNotion,
		ServiceLabel:     "Notion",
		Description:      "Append text blocks to an existing Notion page (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "向 Notion 页面追加内容",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"page_id": map[string]any{"type": "string", "description": "Target Notion page ID"},
				"content": map[string]any{"type": "string", "description": "Text content to append"},
			},
			"required": []string{"page_id", "content"},
		},
	},
	{
		Name:             "notion_update_page_properties",
		ConnectorKey:     protocol.ConnectorNotion,
		ServiceLabel:     "Notion",
		Description:      "Update properties on a Notion page (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "更新 Notion 页面属性",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"page_id":    map[string]any{"type": "string", "description": "Target Notion page ID"},
				"properties": map[string]any{"type": "object", "description": "Notion page properties JSON object"},
			},
			"required": []string{"page_id", "properties"},
		},
	},

	// --- GitHub (Read) ---
	{
		Name:          "github_search_issues",
		ConnectorKey:  protocol.ConnectorGitHub,
		ServiceLabel:  "GitHub",
		Description:   "Search GitHub issues and pull requests.",
		DisplayStatus: "正在搜索 GitHub Issue…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":    map[string]any{"type": "string", "description": "GitHub search query"},
				"per_page": map[string]any{"type": "integer", "description": "Maximum results (default 10)"},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:          "github_list_prs",
		ConnectorKey:  protocol.ConnectorGitHub,
		ServiceLabel:  "GitHub",
		Description:   "List pull requests for a GitHub repository.",
		DisplayStatus: "正在查看 GitHub Pull Request…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner":    map[string]any{"type": "string", "description": "Repository owner"},
				"repo":     map[string]any{"type": "string", "description": "Repository name"},
				"state":    map[string]any{"type": "string", "enum": []string{"open", "closed", "all"}},
				"per_page": map[string]any{"type": "integer"},
			},
			"required": []string{"owner", "repo"},
		},
	},
	{
		Name:          "github_get_issue_or_pr",
		ConnectorKey:  protocol.ConnectorGitHub,
		ServiceLabel:  "GitHub",
		Description:   "Get details of a specific GitHub issue or pull request.",
		DisplayStatus: "正在查看 GitHub 详情…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner":  map[string]any{"type": "string", "description": "Repository owner"},
				"repo":   map[string]any{"type": "string", "description": "Repository name"},
				"number": map[string]any{"type": "integer", "description": "Issue or PR number"},
			},
			"required": []string{"owner", "repo", "number"},
		},
	},
	{
		Name:          "github_list_notifications",
		ConnectorKey:  protocol.ConnectorGitHub,
		ServiceLabel:  "GitHub",
		Description:   "List unread GitHub notifications for the user.",
		DisplayStatus: "正在查看 GitHub 通知…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"all":      map[string]any{"type": "boolean", "description": "Include already-read notifications"},
				"per_page": map[string]any{"type": "integer"},
			},
		},
	},
	{
		Name:          "github_get_file_content",
		ConnectorKey:  protocol.ConnectorGitHub,
		ServiceLabel:  "GitHub",
		Description:   "Read a file from a GitHub repository.",
		DisplayStatus: "正在读取 GitHub 仓库文件…",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner": map[string]any{"type": "string", "description": "Repository owner"},
				"repo":  map[string]any{"type": "string", "description": "Repository name"},
				"path":  map[string]any{"type": "string", "description": "File path in repo"},
				"ref":   map[string]any{"type": "string", "description": "Optional branch/tag/commit SHA"},
			},
			"required": []string{"owner", "repo", "path"},
		},
	},
	// --- GitHub (Write - approval mandatory; force push / merge / delete repo forbidden) ---
	{
		Name:             "github_create_issue",
		ConnectorKey:     protocol.ConnectorGitHub,
		ServiceLabel:     "GitHub",
		Description:      "Create a new GitHub issue in a repository (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "在 GitHub 创建 Issue",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner":  map[string]any{"type": "string", "description": "Repository owner"},
				"repo":   map[string]any{"type": "string", "description": "Repository name"},
				"title":  map[string]any{"type": "string", "description": "Issue title"},
				"body":   map[string]any{"type": "string", "description": "Issue body markdown"},
				"labels": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"required": []string{"owner", "repo", "title"},
		},
	},
	{
		Name:             "github_create_comment",
		ConnectorKey:     protocol.ConnectorGitHub,
		ServiceLabel:     "GitHub",
		Description:      "Post a comment on a GitHub issue or pull request (requires user approval).",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		HumanTitle:       "在 GitHub 发表评论",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner":  map[string]any{"type": "string", "description": "Repository owner"},
				"repo":   map[string]any{"type": "string", "description": "Repository name"},
				"number": map[string]any{"type": "integer", "description": "Issue or PR number"},
				"body":   map[string]any{"type": "string", "description": "Comment text"},
			},
			"required": []string{"owner", "repo", "number", "body"},
		},
	},
}

var builtinCatalogByName map[string]BuiltinToolSpec
var builtinCatalogByConnector map[protocol.OAuthConnectorKey][]BuiltinToolSpec

func init() {
	builtinCatalogByName = make(map[string]BuiltinToolSpec, len(builtinCatalog))
	builtinCatalogByConnector = make(map[protocol.OAuthConnectorKey][]BuiltinToolSpec)
	for _, spec := range builtinCatalog {
		builtinCatalogByName[spec.Name] = spec
		builtinCatalogByConnector[spec.ConnectorKey] = append(builtinCatalogByConnector[spec.ConnectorKey], spec)
	}
	for k := range builtinCatalogByConnector {
		sort.Slice(builtinCatalogByConnector[k], func(i, j int) bool {
			return builtinCatalogByConnector[k][i].Name < builtinCatalogByConnector[k][j].Name
		})
	}
}

func BuiltinSpecByName(name string) (BuiltinToolSpec, bool) {
	spec, ok := builtinCatalogByName[name]
	return spec, ok
}

// HumanizeBuiltinApproval translates raw built-in tool arguments into a concise,
// non-technical approval card title, 3-6 human fields, and risk level.
func HumanizeBuiltinApproval(spec BuiltinToolSpec, rawArgs json.RawMessage) (string, []protocol.ToolApprovalFieldDTO, protocol.ToolApprovalRiskLevel) {
	args := parseArgsMap(rawArgs)
	risk := spec.RiskLevel
	if risk == "" {
		risk = protocol.ToolApprovalRiskWrite
	}
	title := spec.HumanTitle
	if title == "" {
		title = fmt.Sprintf("在 %s 执行操作", spec.ServiceLabel)
	}

	var fields []protocol.ToolApprovalFieldDTO
	addField := func(label, val string, expandable bool) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		if !expandable && utf8.RuneCountInString(val) > 120 {
			val = truncateRunes(val, 120)
			expandable = true
		}
		fields = append(fields, protocol.ToolApprovalFieldDTO{
			Label:      label,
			Value:      val,
			Expandable: expandable,
		})
	}

	switch spec.Name {
	case "google_calendar_create_event":
		addField("日程主题", stringArg(args, "summary"), false)
		addField("开始时间", stringArg(args, "start_time"), false)
		addField("结束时间", stringArg(args, "end_time"), false)
		addField("地点", stringArg(args, "location"), false)
		if attendees := stringSliceArg(args, "attendees"); len(attendees) > 0 {
			addField("参与人", strings.Join(attendees, "、"), false)
		}
		addField("备注", stringArg(args, "description"), utf8.RuneCountInString(stringArg(args, "description")) > 80)

	case "google_calendar_update_event":
		addField("日程主题", stringArg(args, "summary"), false)
		addField("日程编号", stringArg(args, "event_id"), false)
		addField("开始时间", stringArg(args, "start_time"), false)
		addField("结束时间", stringArg(args, "end_time"), false)
		addField("地点", stringArg(args, "location"), false)
		addField("备注", stringArg(args, "description"), utf8.RuneCountInString(stringArg(args, "description")) > 80)

	case "google_calendar_delete_event":
		addField("日程主题", stringArg(args, "summary"), false)
		addField("日程编号", stringArg(args, "event_id"), false)
		cal := stringArg(args, "calendar_id")
		if cal == "" {
			cal = "主日历"
		}
		addField("所在日历", cal, false)

	case "gmail_create_draft", "gmail_send_message":
		addField("收件人", stringArg(args, "to"), false)
		addField("抄送", stringArg(args, "cc"), false)
		addField("主题", stringArg(args, "subject"), false)
		body := stringArg(args, "body")
		addField("正文预览", truncateRunes(body, 280), utf8.RuneCountInString(body) > 100)

	case "notion_create_page":
		addField("页面标题", stringArg(args, "title"), false)
		addField("目标位置", stringArg(args, "parent_id"), false)
		content := stringArg(args, "content")
		addField("正文内容", truncateRunes(content, 280), utf8.RuneCountInString(content) > 100)

	case "notion_append_blocks":
		addField("目标页面", stringArg(args, "page_id"), false)
		content := stringArg(args, "content")
		addField("追加内容", truncateRunes(content, 280), utf8.RuneCountInString(content) > 100)

	case "notion_update_page_properties":
		addField("目标页面", stringArg(args, "page_id"), false)
		if props, ok := args["properties"].(map[string]any); ok {
			keys := make([]string, 0, len(props))
			for k := range props {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			addField("修改属性", strings.Join(keys, "、"), false)
		}

	case "github_create_issue":
		repo := fmt.Sprintf("%s/%s", stringArg(args, "owner"), stringArg(args, "repo"))
		addField("仓库", strings.Trim(repo, "/"), false)
		addField("标题", stringArg(args, "title"), false)
		if labels := stringSliceArg(args, "labels"); len(labels) > 0 {
			addField("标签", strings.Join(labels, "、"), false)
		}
		body := stringArg(args, "body")
		addField("内容摘要", truncateRunes(body, 280), utf8.RuneCountInString(body) > 100)

	case "github_create_comment":
		repo := fmt.Sprintf("%s/%s", stringArg(args, "owner"), stringArg(args, "repo"))
		addField("仓库", strings.Trim(repo, "/"), false)
		if num := intArg(args, "number", 0); num > 0 {
			addField("编号", fmt.Sprintf("#%d", num), false)
		}
		body := stringArg(args, "body")
		addField("评论内容", truncateRunes(body, 280), utf8.RuneCountInString(body) > 100)
	}

	if len(fields) == 0 {
		fields = genericHumanFields(args)
	}
	if len(fields) > 6 {
		fields = fields[:6]
	}
	return title, fields, risk
}

// HumanizeMCPApproval generates human-readable approval card metadata for remote MCP write tools.
func HumanizeMCPApproval(serviceName string, tool protocol.MCPToolMeta, isDestructive bool, rawArgs json.RawMessage) (string, []protocol.ToolApprovalFieldDTO, protocol.ToolApprovalRiskLevel) {
	toolLabel := strings.TrimSpace(tool.Title)
	if toolLabel == "" && tool.Annotations != nil {
		toolLabel = strings.TrimSpace(tool.Annotations.Title)
	}
	if toolLabel == "" {
		toolLabel = humanizeIdentifier(tool.Name)
	}
	title := fmt.Sprintf("在 %s 执行「%s」", strings.TrimSpace(serviceName), toolLabel)
	risk := protocol.ToolApprovalRiskWrite
	if isDestructive {
		risk = protocol.ToolApprovalRiskDestructive
	}
	fields := genericHumanFields(parseArgsMap(rawArgs))
	if len(fields) == 0 {
		fields = []protocol.ToolApprovalFieldDTO{{Label: "操作", Value: toolLabel}}
	}
	if len(fields) > 6 {
		fields = fields[:6]
	}
	return title, fields, risk
}

func genericHumanFields(args map[string]any) []protocol.ToolApprovalFieldDTO {
	if len(args) == 0 {
		return nil
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]protocol.ToolApprovalFieldDTO, 0, min(len(keys), 6))
	for _, k := range keys {
		if len(out) >= 6 {
			break
		}
		valStr := formatHumanValue(args[k])
		if valStr == "" {
			continue
		}
		expandable := utf8.RuneCountInString(valStr) > 100
		if utf8.RuneCountInString(valStr) > 280 {
			valStr = truncateRunes(valStr, 280)
		}
		out = append(out, protocol.ToolApprovalFieldDTO{
			Label:      humanizeIdentifier(k),
			Value:      valStr,
			Expandable: expandable,
		})
	}
	return out
}

var commonFieldLabels = map[string]string{
	"title":       "标题",
	"name":        "名称",
	"summary":     "主题",
	"description": "说明",
	"content":     "内容",
	"body":        "正文",
	"message":     "消息",
	"text":        "文本",
	"to":          "收件人",
	"subject":     "主题",
	"url":         "链接",
	"path":        "路径",
	"id":          "编号",
	"target":      "目标",
	"repo":        "仓库",
	"owner":       "所属",
	"query":       "查询",
}

func humanizeIdentifier(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if label, ok := commonFieldLabels[lower]; ok {
		return label
	}
	cleaned := strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimSpace(raw))
	if cleaned == "" {
		return "参数"
	}
	parts := strings.Fields(cleaned)
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func formatHumanValue(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case bool:
		if val {
			return "是"
		}
		return "否"
	case float64:
		if val == float64(int64(val)) {
			return fmt.Sprintf("%d", int64(val))
		}
		return fmt.Sprintf("%g", val)
	case []any:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			if s := formatHumanValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "、")
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func parseArgsMap(raw json.RawMessage) map[string]any {
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func stringArg(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func intArg(m map[string]any, key string, def int) int {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return def
}

func boolArg(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

func stringSliceArg(m map[string]any, key string) []string {
	raw, ok := m[key]
	if !ok {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, it := range arr {
		if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "…"
}
